package api

import (
	"net/http"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
)

// pathMe is the route of the signed-in user's own document (R-CN10).
const pathMe = "/api/v1/me"

// Endpoints are the bound ports of the media listeners that are on, and
// the apps of the shared servers (R-CN10): an off listener is 0 and
// omitted, an app is omitted when none of its listeners is on. Never an
// address, never a path.
type Endpoints struct {
	HTTP    int    `json:"http,omitempty"`
	HTTPS   int    `json:"https,omitempty"`
	RTMP    int    `json:"rtmp,omitempty"`
	RTMPS   int    `json:"rtmps,omitempty"`
	RTMPApp string `json:"rtmp_app,omitempty"`
	RTSP    int    `json:"rtsp,omitempty"`
	RTSPS   int    `json:"rtsps,omitempty"`
	RTSPApp string `json:"rtsp_app,omitempty"`
	SRT     int    `json:"srt,omitempty"`
	SRTApp  string `json:"srt_app,omitempty"`
}

// Me is the document of GET /api/v1/me: who the caller is and what the
// console needs to build play URLs (R-CN10).
type Me struct {
	Name string    `json:"name"`
	Role auth.Role `json:"role"`
	// Streams is the user's mint list (auth.Users.MayMint) for any role
	// that mints: null when the user has none, and always null for a
	// viewer, who cannot mint.
	Streams   []string  `json:"streams"`
	Version   string    `json:"version"`
	Endpoints Endpoints `json:"endpoints"`
}

// me answers the caller's own document, read from the users set the
// wrapper let it in by.
func (a *API) me(w http.ResponseWriter, r *http.Request) {
	doc, ok := a.meOf(sessionOf(r))
	if !ok {
		// The set is immutable and just verified the name: never here.
		writeError(w, http.StatusInternalServerError, codeInternal, msgInternal, nil)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

// meOf is the document of the user the wrapper let in; false when the set
// it was let in by does not have the name.
func (a *API) meOf(info *session) (Me, bool) {
	role, streams, ok := info.users.Info(info.user)
	if !ok {
		return Me{}, false
	}
	if role == auth.Viewer {
		streams = nil
	}
	return Me{
		Name:      info.user,
		Role:      role,
		Streams:   streams,
		Version:   a.opt.Version,
		Endpoints: a.opt.Backend.Endpoints(),
	}, true
}
