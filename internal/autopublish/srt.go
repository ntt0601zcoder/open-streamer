package autopublish

import (
	"errors"

	srt "github.com/datarhei/gosrt"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
)

// SRT returns the publish handler of the shared SRT listener
// (srtout.Options.Publish).
func (s *Service) SRT() srtout.PublishHandler { return srtHandler{s: s} }

// srtHandler is the SRT adapter.
type srtHandler struct{ s *Service }

// AnswerPublish returns at once: it answers req from a goroutine of its
// own, at most maxSRTPending at a time, and rejects beyond that
// (REJ_RESOURCE, counted limit). Every request is answered, Accepted or
// Rejected: gosrt keeps one nobody answers. Once Run returned it is
// rejected at once (REJ_CLOSE) and counted nowhere.
func (h srtHandler) AnswerPublish(req srt.ConnRequest, resource, query string) {
	s := h.s
	if s.stopped.Load() {
		req.Reject(srt.REJ_CLOSE)
		return
	}
	select {
	case s.srtSlots <- struct{}{}:
	default:
		s.sess.CountRefusedPublish(sessions.SRT, refuseLimit)
		req.Reject(srt.REJ_RESOURCE)
		return
	}
	go func() {
		defer func() { <-s.srtSlots }()
		s.answerSRT(req, resource, query)
	}()
}

// answerSRT resolves req and accepts or rejects it: an encrypted request
// is REJ_RESOURCE (encrypted), a token refusal REJX_UNAUTHORIZED, every
// other refusal REJ_RESOURCE. An accepted connection is published; a
// refused offer closes it.
func (s *Service) answerSRT(req srt.ConnRequest, resource, query string) {
	if req.IsEncrypted() {
		s.sess.CountRefusedPublish(sessions.SRT, refuseEncrypted)
		req.Reject(srt.REJ_RESOURCE)
		return
	}
	t, err := s.Resolve(Request{
		Protocol: sessions.SRT, Path: resource, Query: sessions.QueryOf(query),
		Remote: sessions.RemoteOf(req.RemoteAddr()),
	})
	if err != nil {
		req.Reject(rejectionOf(err))
		return
	}
	conn, err := req.Accept()
	if err != nil {
		return // gosrt answered it; nothing was opened
	}
	p := publish.NewTS(conn, conn.RemoteAddr())
	if s.Publish(t, p) != nil {
		_ = p.Close()
	}
}

// rejectionOf is the SRT answer to a refusal of Resolve.
func rejectionOf(err error) srt.RejectionReason {
	if errors.Is(err, ErrRefused) {
		return srt.REJX_UNAUTHORIZED
	}
	return srt.REJ_RESOURCE
}
