package srtp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

const (
	cryptoK    = exampleKey
	cryptoLine = "1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK
)

// cryptoRows are the a=crypto values of the plan, and more; want is nil,
// ErrCrypto or ErrSuite.
var cryptoRows = []struct {
	value string
	tag   int
	want  error
}{
	{cryptoLine, 1, nil},
	{"2  AES_CM_128_HMAC_SHA1_80\tinline:" + cryptoK + "|2^20", 2, nil},
	{cryptoLine + " WSH=64", 1, nil},
	{cryptoLine + " WSH=128 -NEWPARAM=1", 1, nil},
	{cryptoLine + " -NEWPARAM=1", 1, nil},
	{cryptoLine + "|1048576", 1, nil},
	{cryptoLine + "|2^48", 1, nil},
	{cryptoLine + "|281474976710656", 1, nil},
	{cryptoLine + "|1", 1, nil},
	{cryptoLine + "|2^0", 1, nil},
	{"999999999 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 999999999, nil},
	{" \t1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK + " \t", 1, nil},

	// A lifetime that is malformed or over 2^48.
	{cryptoLine + "|2^49", 0, srtp.ErrCrypto},
	{cryptoLine + "|2^", 0, srtp.ErrCrypto},
	{cryptoLine + "|abc", 0, srtp.ErrCrypto},
	{cryptoLine + "|281474976710657", 0, srtp.ErrCrypto},
	{cryptoLine + "|99999999999999999999999999", 0, srtp.ErrCrypto},
	{cryptoLine + "|0", 0, srtp.ErrCrypto},
	{cryptoLine + "|020", 0, srtp.ErrCrypto},
	{cryptoLine + "|2^020", 0, srtp.ErrCrypto},
	{cryptoLine + "|2^2x", 0, srtp.ErrCrypto},
	{cryptoLine + "|-5", 0, srtp.ErrCrypto},
	{cryptoLine + "|", 0, srtp.ErrCrypto},
	{cryptoLine + "|2^20|2^20", 0, srtp.ErrCrypto},
	{cryptoLine + "|2^20|", 0, srtp.ErrCrypto},
	{cryptoLine + "|2^20|1:4|1:4", 0, srtp.ErrCrypto},
	{cryptoLine + "|1:4|2^20", 0, srtp.ErrCrypto},
	// An MKI, with and without a lifetime; a malformed one.
	{cryptoLine + "|1066:4", 0, srtp.ErrSuite},
	{cryptoLine + "|2^20|1:4", 0, srtp.ErrSuite},
	{cryptoLine + "|1:128", 0, srtp.ErrSuite},
	{cryptoLine + "|1:129", 0, srtp.ErrCrypto},
	{cryptoLine + "|1:0", 0, srtp.ErrCrypto},
	{cryptoLine + "|1:", 0, srtp.ErrCrypto},
	{cryptoLine + "|:4", 0, srtp.ErrCrypto},
	{cryptoLine + "|x:4", 0, srtp.ErrCrypto},
	{cryptoLine + "|1:4:4", 0, srtp.ErrCrypto},
	{cryptoLine + "|01:4", 0, srtp.ErrCrypto},
	// Session parameters.
	{cryptoLine + " KDR=0", 0, srtp.ErrSuite},
	{cryptoLine + " KDR=1", 0, srtp.ErrSuite},
	{cryptoLine + " KDR=24", 0, srtp.ErrSuite},
	{cryptoLine + " NEWPARAM=1", 0, srtp.ErrSuite},
	{cryptoLine + " UNENCRYPTED_SRTP", 0, srtp.ErrSuite},
	{cryptoLine + " UNENCRYPTED_SRTCP", 0, srtp.ErrSuite},
	{cryptoLine + " UNAUTHENTICATED_SRTP", 0, srtp.ErrSuite},
	{cryptoLine + " FEC_ORDER=FEC_SRTP", 0, srtp.ErrSuite},
	{cryptoLine + " FEC_KEY=inline:" + cryptoK, 0, srtp.ErrSuite},
	{cryptoLine + " WSH=64 KDR=2", 0, srtp.ErrSuite},
	{cryptoLine + " -OPT KDR=2 WSH=64", 0, srtp.ErrSuite},
	{cryptoLine + " WSH=", 0, srtp.ErrCrypto},
	{cryptoLine + " WSH=6", 0, srtp.ErrCrypto},
	{cryptoLine + " WSH=6x", 0, srtp.ErrCrypto},
	{cryptoLine + " -", 0, srtp.ErrCrypto},
	{cryptoLine + " PARAM\x01", 0, srtp.ErrCrypto},
	{cryptoLine + " PÄRAM", 0, srtp.ErrCrypto},
	{cryptoLine + " KDR=1 PARAM\x7f", 0, srtp.ErrCrypto},
	// The key.
	{cryptoLine + "==", 0, srtp.ErrCrypto},
	{cryptoLine + ";inline:" + cryptoK, 0, srtp.ErrSuite},
	{cryptoLine + "|2^20|1:4;inline:" + otherKey + "|2^20|2:4", 0, srtp.ErrSuite},
	{cryptoLine + ";", 0, srtp.ErrCrypto},
	{cryptoLine + ";;inline:" + cryptoK, 0, srtp.ErrCrypto},
	{cryptoLine + ";inline", 0, srtp.ErrCrypto},
	{cryptoLine + ";:x", 0, srtp.ErrCrypto},
	{"1 AES_CM_128_HMAC_SHA1_80 key:" + cryptoK, 0, srtp.ErrCrypto},
	{"1 AES_CM_128_HMAC_SHA1_80 INLINE:" + cryptoK, 0, srtp.ErrCrypto},
	{"1 AES_CM_128_HMAC_SHA1_80 inline:", 0, srtp.ErrCrypto},
	{"1 AES_CM_128_HMAC_SHA1_80 " + cryptoK, 0, srtp.ErrCrypto},
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK[:39] + "!", 0, srtp.ErrCrypto},  // bad base64
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK[:39] + "=", 0, srtp.ErrCrypto},  // padding inside
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK[:38] + "-_", 0, srtp.ErrCrypto}, // the URL alphabet
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK[:20] + "\n" + cryptoK[21:], 0, srtp.ErrCrypto},
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK[:20] + "\r\n" + cryptoK[22:], 0, srtp.ErrCrypto},
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK[:36] + "dQ==", 0, srtp.ErrCrypto},         // 28 bytes, padded to 40 characters
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK[:38] + "A=", 0, srtp.ErrCrypto},           // 29 bytes
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK[:39], 0, srtp.ErrCrypto},                  // 39 characters
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK + "AA==", 0, srtp.ErrCrypto},              // 31 bytes
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK + "AA", 0, srtp.ErrCrypto},                // 31 bytes, unpadded
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK + "AAAA", 0, srtp.ErrCrypto},              // 33 bytes
	{"1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK + cryptoK[:22] + "==", 0, srtp.ErrCrypto}, // 46 bytes, an AES-256 key
	// The suite.
	{"1 AES_CM_128_HMAC_SHA1_32 inline:" + cryptoK, 0, srtp.ErrSuite},
	{"1 AES_256_CM_HMAC_SHA1_80 inline:" + cryptoK + cryptoK[:22] + "==", 0, srtp.ErrSuite},
	{"1 AEAD_AES_128_GCM inline:" + cryptoK[:38] + "==", 0, srtp.ErrSuite},
	{"1 F8_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrSuite},
	{"1 aes_cm_128_hmac_sha1_80 inline:" + cryptoK, 0, srtp.ErrSuite},
	{"1 AES_CM_128_HMAC_SHA1_800 inline:" + cryptoK, 0, srtp.ErrSuite},
	{"1 AES_CM_128_HMAC_SHA1_8 inline:" + cryptoK, 0, srtp.ErrSuite},
	{"1 AES-CM-128 inline:" + cryptoK, 0, srtp.ErrCrypto},
	// The shape and the tag.
	{"", 0, srtp.ErrCrypto},
	{" ", 0, srtp.ErrCrypto},
	{"1", 0, srtp.ErrCrypto},
	{"1 AES_CM_128_HMAC_SHA1_80", 0, srtp.ErrCrypto},
	{"1 AES_CM_128_HMAC_SHA1_32", 0, srtp.ErrCrypto},
	{"0 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto},
	{"000 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto},
	{"007 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto}, // RFC 4568 §4.1: no leading zeroes
	{"01 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto},
	{"x AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto},
	{"-1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto},
	{"+1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto},
	{"1x AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto},
	{"1234567890 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto},
	{"1\nAES_CM_128_HMAC_SHA1_80\ninline:" + cryptoK, 0, srtp.ErrCrypto},
	{"a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:" + cryptoK, 0, srtp.ErrCrypto},
}

func TestParseCrypto(t *testing.T) {
	want := keysOf(t, cryptoK)
	for _, row := range cryptoRows {
		tag, k, err := srtp.ParseCrypto(row.value)
		if row.want != nil {
			require.ErrorIs(t, err, row.want, "%q", row.value)
			require.Zero(t, tag, "%q", row.value)
			require.Equal(t, srtp.Keys{}, k, "%q", row.value)
			continue
		}
		require.NoError(t, err, "%q", row.value)
		require.Equal(t, row.tag, tag, "%q", row.value)
		require.True(t, want == k, "%q: another key", row.value)
	}

	_, k, err := srtp.ParseCrypto(cryptoLine)
	require.NoError(t, err)
	require.Equal(t, cryptoLine, srtp.FormatCrypto(1, k))
	// The key is the first 16 bytes and the salt the 14 after them.
	_, other, err := srtp.ParseCrypto("1 AES_CM_128_HMAC_SHA1_80 inline:" + otherKey)
	require.NoError(t, err)
	require.False(t, other == k)
}

func TestParseCryptoErrorsQuoteNothing(t *testing.T) {
	failing := 0
	for _, row := range cryptoRows {
		if row.want == nil {
			continue
		}
		failing++
		_, _, err := srtp.ParseCrypto(row.value)
		require.Error(t, err, "%q", row.value)
		require.Equal(t, row.want.Error(), err.Error(), "%q", row.value)
		require.NotContains(t, err.Error(), cryptoK[:8])
	}
	require.Greater(t, failing, 60)
	require.Equal(t, "srtp: invalid crypto attribute", srtp.ErrCrypto.Error())
	require.Equal(t, "srtp: unsupported crypto suite or parameter", srtp.ErrSuite.Error())
}

func TestFormatCrypto(t *testing.T) {
	seen := map[string]bool{}
	plainRTP, plainRTCP := simpleRTP(3, 4), compound(4)
	for i := range 100 {
		k := srtp.NewKeys()
		line := srtp.FormatCrypto(i+1, k)
		prefix, inline, ok := strings.Cut(line, " inline:")
		require.True(t, ok, "the shape")
		require.Len(t, inline, 40)
		require.NotContains(t, inline, "=")
		fields := strings.Fields(prefix)
		require.Len(t, fields, 2)
		require.Equal(t, srtp.Suite, fields[1])
		require.False(t, seen[inline], "a key drawn twice")
		seen[inline] = true

		tag, parsed, err := srtp.ParseCrypto(line)
		require.NoError(t, err)
		require.Equal(t, i+1, tag)
		require.True(t, parsed == k)

		tx, rx := srtp.NewContext(k), srtp.NewContext(parsed)
		got, err := rx.UnprotectRTP(nil, mustProtectRTP(t, tx, plainRTP))
		require.NoError(t, err)
		require.Equal(t, plainRTP, got)
		got, err = rx.UnprotectRTCP(nil, mustProtectRTCP(t, tx, plainRTCP))
		require.NoError(t, err)
		require.Equal(t, plainRTCP, got)
	}
	require.Equal(t, "AES_CM_128_HMAC_SHA1_80", srtp.Suite)
}

func FuzzParseCrypto(f *testing.F) {
	for _, row := range cryptoRows {
		f.Add(row.value)
	}
	f.Fuzz(func(t *testing.T, value string) {
		tag, k, err := srtp.ParseCrypto(value)
		if err != nil {
			require.True(t, err == srtp.ErrCrypto || err == srtp.ErrSuite, "%v", err)
			require.Zero(t, tag)
			require.True(t, k == srtp.Keys{})
			return
		}
		require.Positive(t, tag)
		// What parses formats to a line that parses to the same.
		tag2, k2, err := srtp.ParseCrypto(srtp.FormatCrypto(tag, k))
		require.NoError(t, err)
		require.Equal(t, tag, tag2)
		require.True(t, k == k2)
	})
}
