package soak

import "encoding/base64"

// Secrets are the values that no record may hold. The canaries are planted
// where a leak of the server would come from, so that the guard finds them
// if the server shows them.
type Secrets struct {
	Editor, Viewer User

	// Real secrets of the server: the key of its tokens, that of the policy
	// soak-token, the webhook's, and the output passphrase of s-srtc.
	TokenSecret, PolicySecret, HookSecret, SRTPassphrase string

	// Canaries: a webhook header's value, the passwords of MediaMTX's two
	// users, the input passphrase of s-srtl, and the s of s-srtc's stream ID.
	HookHeader, MTXReadPass, MTXPubPass, SRTInPassphrase, SRTStreamS string
}

// mtxReader is the user name that MTXReadPass belongs to.
const mtxReader = "soak-mtx"

// List is every secret value, and the form that MTXReadPass takes in a
// Basic Authorization header.
func (s Secrets) List() []string {
	return []string{
		s.Editor.Password, s.Viewer.Password,
		s.TokenSecret, s.PolicySecret, s.HookSecret, s.SRTPassphrase,
		s.HookHeader, s.MTXReadPass, s.MTXPubPass, s.SRTInPassphrase, s.SRTStreamS,
		base64.StdEncoding.EncodeToString([]byte(mtxReader + ":" + s.MTXReadPass)),
	}
}

// SourceArgs are the values that a source's command line may hold: ffmpeg
// takes an SRT passphrase in no other way.
func (s Secrets) SourceArgs() []string { return []string{s.SRTInPassphrase} }
