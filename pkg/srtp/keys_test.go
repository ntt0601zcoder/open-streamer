package srtp_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

// RFC 3711 Appendix B.2: the AES-CM keystream.
func TestKeystreamRFC3711B2(t *testing.T) {
	key := unhex(t, "2B7E151628AED2A6ABF7158809CF4F3C")
	salt := unhex(t, "F0F1F2F3F4F5F6F7F8F9FAFBFCFD")
	ks := srtp.Keystream(key, salt, 0, 0, 16*(0xFF01+1))
	for _, row := range []struct {
		block int
		want  string
	}{
		{0, "E03EAD0935C95E80E166B16DD92B4EB4"},
		{1, "D23513162B02D0F72A43A2FE4A5F97AB"},
		{2, "41E95B3BB0A2E8DD477901E4FCA894C0"},
		{0xFEFF, "EC8CDF7398607CB0F2D21675EA9EA1E4"},
		{0xFF00, "362B7C3C6773516318A077D7FC5073AE"},
		{0xFF01, "6A2CC3787889374FBEB4C81B17BA6C44"},
	} {
		got := strings.ToUpper(hex.EncodeToString(ks[16*row.block : 16*row.block+16]))
		require.Equal(t, row.want, got, "block %#x", row.block)
	}
}

// The IV of RFC 3711 §4.1.1: the SSRC enters at 2^64 and the index at 2^16.
// With a zero salt, SSRC and index, the keystream is AES of the counter; the
// same block under a salt that equals the shifted SSRC and index is that of a
// zero salt with them, which pins where each is placed.
func TestKeystreamIVPlacement(t *testing.T) {
	key := unhex(t, "2B7E151628AED2A6ABF7158809CF4F3C")
	const ssrc, index = 0xA1B2C3D4, 0x0102030405FF
	// (ssrc * 2^64) XOR (index * 2^16), without the two counter bytes.
	salt := unhex(t, "00000000"+"A1B2C3D4"+"0102030405FF")
	require.Equal(t,
		srtp.Keystream(key, salt, 0, 0, 48),
		srtp.Keystream(key, make([]byte, srtp.SaltLen), ssrc, index, 48))
	require.Equal(t,
		srtp.Keystream(key, make([]byte, srtp.SaltLen), 0, 0, 48),
		srtp.Keystream(key, salt, ssrc, index, 48))
}

// RFC 3711 Appendix B.3: the key derivation, at index 0.
func TestKeyDerivationRFC3711B3(t *testing.T) {
	master := unhex(t, "E1F97A0D3E018BE0D64FA32C06DE4139"+"0EC675AD498AFEEBB6960B3AABE6")
	sk := srtp.NewContext(srtp.KeysFromBytes(master)).SessionKeys()
	up := func(b []byte) string { return strings.ToUpper(hex.EncodeToString(b)) }
	require.Equal(t, "C61E7A93744F39EE10734AFE3FF7A087", up(sk.RTPKey))
	require.Equal(t, "30CBBC08863D8C85D49DB34A9AE1", up(sk.RTPSalt))
	require.Equal(t, "CEBE321F6FF7716B6FD4AB49AF256A156D38BAA4", up(sk.RTPAuth))

	// The SRTCP keys are the same derivation under labels 3, 4 and 5: all
	// six differ, and the lengths are the suite's.
	require.Len(t, sk.RTCPKey, srtp.KeyLen)
	require.Len(t, sk.RTCPSalt, srtp.SaltLen)
	require.Len(t, sk.RTCPAuth, 20)
	all := [][]byte{sk.RTPKey, sk.RTPSalt, sk.RTPAuth, sk.RTCPKey, sk.RTCPSalt, sk.RTCPAuth}
	for i := range all {
		for j := i + 1; j < len(all); j++ {
			require.NotEqual(t, all[i][:srtp.SaltLen], all[j][:srtp.SaltLen], "%d and %d", i, j)
		}
	}
}

func TestNewKeys(t *testing.T) {
	seen := map[srtp.Keys]bool{}
	for range 100 {
		seen[srtp.NewKeys()] = true
	}
	require.Len(t, seen, 100)
	require.NotContains(t, seen, srtp.Keys{})
}

func TestKeysFromBytesLength(t *testing.T) {
	require.Panics(t, func() { srtp.KeysFromBytes(make([]byte, 29)) })
	// A session key of another size is a programming error, and its panic
	// says the size only.
	require.PanicsWithValue(t, "srtp: crypto/aes: invalid key size 15", func() {
		srtp.Keystream(make([]byte, 15), make([]byte, srtp.SaltLen), 0, 0, 16)
	})
}

// needles are the forms a secret takes when it leaks through a formatter.
func needles(secret []byte) []string {
	dec := strings.Trim(fmt.Sprintf("%d", secret), "[]")
	return []string{
		base64.StdEncoding.EncodeToString(secret),
		base64.RawStdEncoding.EncodeToString(secret),
		hex.EncodeToString(secret),
		strings.ToUpper(hex.EncodeToString(secret)),
		dec,
	}
}

func TestKeysHidden(t *testing.T) {
	_, k, err := srtp.ParseCrypto("1 AES_CM_128_HMAC_SHA1_80 inline:" + exampleKey)
	require.NoError(t, err)
	c := srtp.NewContext(k)
	mustProtectRTP(t, c, simpleRTP(1, 0x11))
	mustProtectRTCP(t, c, senderReport(0x11, 1))

	raw, err := base64.StdEncoding.DecodeString(exampleKey)
	require.NoError(t, err)
	sk := c.SessionKeys()
	secrets := map[string][]byte{
		"master key": raw[:srtp.KeyLen], "master salt": raw[srtp.KeyLen:], "key and salt": raw,
		"SRTP key": sk.RTPKey, "SRTP salt": sk.RTPSalt, "SRTP auth": sk.RTPAuth,
		"SRTCP key": sk.RTCPKey, "SRTCP salt": sk.RTCPSalt, "SRTCP auth": sk.RTCPAuth,
	}
	// The needles are real: a byte slice does leak under these verbs.
	leak := fmt.Sprintf("%v %x %X %d", raw, raw, raw, raw) + base64.StdEncoding.EncodeToString(raw)
	for _, n := range needles(raw) {
		require.Contains(t, leak+base64.RawStdEncoding.EncodeToString(raw), n)
	}

	const verbs = "%v %+v %#v %s %x %X %q %d"
	const hiddenK, hiddenC = "srtp.Keys(hidden)", "srtp.Context(hidden)"
	eight := func(s string) string { return strings.TrimSuffix(strings.Repeat(s+" ", 8), " ") }
	args := func(v any) []any { return []any{v, v, v, v, v, v, v, v} }

	require.Equal(t, eight(hiddenK), fmt.Sprintf(verbs, args(k)...))
	require.Equal(t, eight(hiddenK), fmt.Sprintf(verbs, args(&k)...))
	require.Equal(t, eight(hiddenC), fmt.Sprintf(verbs, args(c)...))
	require.Equal(t, hiddenK, k.String())
	require.Equal(t, hiddenK, (&k).String())
	require.Equal(t, hiddenC, c.String())
	require.Equal(t, hiddenK, fmt.Sprint(k))
	require.Equal(t, hiddenC, fmt.Sprint(c))

	renderings := make([]string, 0, 20)
	renderings = append(renderings,
		fmt.Sprintf(verbs, args(k)...),
		fmt.Sprintf(verbs, args(&k)...),
		fmt.Sprintf(verbs, args(c)...),
		fmt.Sprintf(verbs, args(struct{ K srtp.Keys }{k})...),
		fmt.Sprintf(verbs, args(struct{ K *srtp.Keys }{&k})...),
		fmt.Sprintf(verbs, args(struct{ C *srtp.Context }{c})...),
		fmt.Sprintf(verbs, args([]srtp.Keys{k})...),
		fmt.Sprintf(verbs, args(map[string]*srtp.Context{"c": c})...),
		k.String(), (&k).String(), c.String(),
	)
	require.Contains(t, renderings[3], hiddenK)
	require.Contains(t, renderings[4], hiddenK)
	require.Contains(t, renderings[5], hiddenC)

	var text, js bytes.Buffer
	slog.New(slog.NewTextHandler(&text, &slog.HandlerOptions{Level: slog.LevelDebug})).
		Debug("keys", "k", k, "kp", &k, "c", c, slog.Any("any", k), slog.Group("g", "k", k, "c", c))
	slog.New(slog.NewJSONHandler(&js, &slog.HandlerOptions{Level: slog.LevelDebug})).
		Debug("keys", "k", k, "kp", &k, "c", c, slog.Any("any", k), slog.Group("g", "k", k, "c", c))
	require.Contains(t, text.String(), "k=srtp.Keys(hidden) kp=srtp.Keys(hidden) c=srtp.Context(hidden)")
	require.Contains(t, js.String(), `"k":"srtp.Keys(hidden)","kp":"srtp.Keys(hidden)","c":"srtp.Context(hidden)"`)
	renderings = append(renderings, text.String(), js.String())

	for _, v := range []any{k, &k, c, struct{ K srtp.Keys }{k}} {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		renderings = append(renderings, string(b))
	}

	for i, r := range renderings {
		for name, secret := range secrets {
			for _, n := range needles(secret) {
				require.NotContains(t, r, n, "rendering %d holds the %s", i, name)
			}
		}
	}

	// A nil pointer formats without a panic and without a key.
	var nk *srtp.Keys
	var nc *srtp.Context
	require.NotPanics(t, func() { _ = fmt.Sprintf(verbs, args(nk)...) + fmt.Sprintf(verbs, args(nc)...) })
	require.Equal(t, hiddenC, nc.String())
}
