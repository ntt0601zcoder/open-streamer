module github.com/ntt0601zcoder/open-streamer/v2

go 1.26.12

require (
	github.com/Eyevinn/mp4ff v0.52.0
	github.com/asticode/go-astiav v0.41.0
	github.com/datarhei/gosrt v0.13.0
	github.com/oschwald/maxminddb-golang/v2 v2.10.0
	github.com/pion/rtp v1.10.6
	github.com/pion/sdp/v3 v3.0.20
	github.com/stretchr/testify v1.12.1
	go.yaml.in/yaml/v3 v3.0.5
	google.golang.org/protobuf v1.36.12
)

require (
	github.com/asticode/go-astikit v0.42.0 // indirect
	github.com/benburkert/openpgp v0.0.0-20160410205803-c2471f86866c // indirect
	github.com/pion/randutil v0.1.0 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
)

// gosrt v0.13.0 with four fixes, marked "open-streamer" in
// third_party/gosrt (README.open-streamer there): a retransmitted data packet
// is encrypted again under the current key instead of resent as the
// ciphertext of a key the receiver may have replaced since; a key is
// used once the receiver has confirmed it; a listener does not share its UDP
// port with another one; and the drift of the peer's clock is measured right
// across the wrap of the timestamp.
replace github.com/datarhei/gosrt => ./third_party/gosrt
