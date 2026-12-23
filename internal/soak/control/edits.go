package control

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
)

// The times of the edits and of the churn. No speed divides them: they are
// the server's, or allowances for it.
const (
	schedChurnWindow = 52 * time.Second  // of stream-churn: the file's turn, and the recovery bound
	schedFileWait    = 30 * time.Second  // the file put above s-churn's input takes over within this
	schedReapWait    = 300 * time.Second // a runtime stream is reaped within this, or the operation ends
	schedPublishers  = 4                 // runtime-churn takes its publishers in turn
	schedMadeIn      = 10 * time.Second  // a publisher that ran this long has made its runtime stream
)

// put sends a stream's document as st has it, under the config's lock, and
// records what the server answered against expect. It reports whether the
// server took the document.
func (s *Scheduler) put(op *schedOp, name string, st schedState, expect string) bool {
	d, ok := s.doc(name, st)
	if !ok {
		s.edit(op, []string{name}, expect, "missing")
		return false
	}
	var applied string
	var err error
	s.config(func() { applied, err = s.o.Editor.PutStream(op.ctx, d) })
	s.edit(op, []string{name}, expect, schedGot(applied, err))
	return err == nil
}

// editOutputs toggles the httpts output of s-srtl, then the user agent that
// the policy soak-rules denies, and tries a play of s-rtmp with the agent
// that is denied now.
func (s *Scheduler) editOutputs(op *schedOp) {
	st := s.now()
	s.planned(op, []string{schedOutputStream}, schedBound("recovery"))
	st.httpts = !st.httpts
	if s.put(op, schedOutputStream, st, "outputs") {
		s.set(func(v *schedState) { v.httpts = st.httpts })
	}

	st.agentB = !st.agentB
	p, ok := s.policy(st)
	if !ok {
		s.edit(op, nil, "updated", "missing")
		return
	}
	var applied string
	var err error
	s.config(func() { applied, err = s.o.Editor.PutPolicy(op.ctx, p) })
	s.edit(op, nil, "updated", schedGot(applied, err))
	if err != nil {
		return
	}
	s.set(func(v *schedState) { v.agentB = st.agentB })
	if s.o.PlayAs == nil || !slices.Contains(s.o.Plan.Streams, schedPolicyStream) {
		return
	}
	got := ""
	if status, err := s.o.PlayAs(op.ctx, schedPolicyStream, schedAgent(st.agentB)); err != nil {
		got = schedKind(err)
	} else {
		got = strconv.Itoa(status)
	}
	s.edit(op, []string{schedPolicyStream}, strconv.Itoa(http.StatusForbidden), got)
}

// editLive toggles the audio language of s-vod, then gives the watermark
// text of abr-sw the language that s-vod has.
func (s *Scheduler) editLive(op *schedOp) {
	st := s.now()
	st.lang = schedLang(st.lang != "vi")
	if s.put(op, schedLangStream, st, "live") {
		s.set(func(v *schedState) { v.lang = st.lang })
	}
	st = s.now()
	if st.markLang == st.lang {
		return // the language's edit failed: the text has it already
	}
	st.markLang = st.lang
	if s.put(op, schedMarkStream, st, "live") {
		s.set(func(v *schedState) { v.markLang = st.markLang })
	}
}

// editTimeout toggles the timeout of s-udp's input, which the server
// applies without opening the input again.
func (s *Scheduler) editTimeout(op *schedOp) {
	st := s.now()
	st.timeout = 22 - st.timeout // 10 and 12
	if s.put(op, schedTimeoutStream, st, "live") {
		s.set(func(v *schedState) { v.timeout = st.timeout })
	}
}

// editRebuild toggles the layout of s-httpts, and at every second
// operation, the one that gives it its audio back, the bitrate of
// abr-churn's rendition. Each is a rebuild, with a window of its own stream.
func (s *Scheduler) editRebuild(op *schedOp) {
	st := s.now()
	ladder := st.video
	s.planned(op, []string{schedLayoutStream}, schedBound("recovery"))
	st.video = !st.video
	if s.put(op, schedLayoutStream, st, "rebuild") {
		s.set(func(v *schedState) { v.video = st.video })
	}
	if !ladder {
		return
	}
	st = s.now()
	s.planned(op, []string{schedLadderStream}, schedBound("recovery"))
	st.bitrate = 620 - st.bitrate // 300 and 320
	if s.put(op, schedLadderStream, st, "rebuild") {
		s.set(func(v *schedState) { v.bitrate = st.bitrate })
	}
}

// templateRebuild toggles the thumbnail interval of the template soak-edit
// in the config's text, which rebuilds the stream of that template.
func (s *Scheduler) templateRebuild(op *schedOp) {
	st := s.now()
	s.planned(op, []string{schedTemplateOf}, schedBound("recovery"))
	st.thumb = 30 - st.thumb // 10 and 20
	var applied map[string]string
	var err error
	s.config(func() {
		text, etag, e := s.o.Editor.Config(op.ctx)
		if e == nil {
			text, e = schedSetThumbnail(text, st.thumb)
		}
		if e == nil {
			applied, e = s.o.Editor.PutConfig(op.ctx, text, etag)
		}
		err = e
	})
	s.edit(op, []string{schedTemplateOf}, "rebuild", schedGot(applied[schedTemplateOf], err))
	if err == nil {
		s.set(func(v *schedState) { v.thumb = st.thumb })
	}
}

// configPut writes the config's text back as the server gave it, which
// changes no stream. A 412 is another writer's: it is recorded, and the
// text is not sent again.
func (s *Scheduler) configPut(op *schedOp) {
	var applied map[string]string
	var err error
	s.config(func() {
		text, etag, e := s.o.Editor.Config(op.ctx)
		if e == nil {
			applied, e = s.o.Editor.PutConfig(op.ctx, text, etag)
		}
		err = e
	})
	var streams []string
	got := schedGot("unchanged", err)
	for _, name := range slices.Sorted(maps.Keys(applied)) {
		if err == nil && applied[name] != "unchanged" {
			streams, got = []string{name}, schedGot(applied[name], nil)
			break
		}
	}
	s.edit(op, streams, "unchanged", got)
}

// reload asks the server to read its config file again, which has not
// changed.
func (s *Scheduler) reload(op *schedOp) {
	var err error
	s.config(func() { err = s.o.Editor.Reload(op.ctx) })
	s.edit(op, nil, "ok", schedDone(err))
}

// assetRefresh puts the other of the two watermark images in place.
func (s *Scheduler) assetRefresh(op *schedOp) {
	st := s.now()
	mark := s.o.Marks[0]
	if !st.markB {
		mark = s.o.Marks[1]
	}
	err := s.o.Editor.PutAsset(op.ctx, schedAsset, mark)
	s.edit(op, []string{"abr-nv"}, "ok", schedDone(err))
	if err == nil {
		s.set(func(v *schedState) { v.markB = !st.markB })
	}
}

// schedInputs is what stream-churn reads of a stream's status.
type schedInputs struct {
	Active int `json:"active_input"`
	Stats  []struct {
		Index int    `json:"index"`
		State string `json:"state"`
		Kbps  int    `json:"bitrate_kbps"`
	} `json:"input_stats"`
}

// streamChurn deletes s-churn, makes it again on its copy input, and puts
// a looping file above that input. The file must take over within 30 s,
// and be read at its own pace while it stands by: a file read as fast as
// the disk gives it shows as a bitrate far above its own.
func (s *Scheduler) streamChurn(op *schedOp) {
	name := schedChurnStream
	s.planned(op, []string{name}, schedChurnWindow)
	plain, ok := s.base(name)
	if !ok {
		s.edit(op, []string{name}, "created", "missing")
		return
	}
	filed := plain.Clone()
	filed.Inputs = append([]spec.Input{{URL: schedShortInput}}, filed.Inputs...)
	added := false
	s.config(func() {
		if s.now().churn {
			err := s.o.Editor.DeleteStream(op.ctx, name)
			s.edit(op, []string{name}, "deleted", schedGot("deleted", err))
			if err != nil {
				return // it is still there, as it was
			}
			s.set(func(v *schedState) { v.churn = false })
		}
		applied, err := s.o.Editor.PutStream(op.ctx, plain)
		s.edit(op, []string{name}, "created", schedGot(applied, err))
		if err != nil {
			return
		}
		s.set(func(v *schedState) { v.churn = true })
		applied, err = s.o.Editor.PutStream(op.ctx, filed)
		s.edit(op, []string{name}, "live", schedGot(applied, err))
		added = err == nil
	})
	if !added {
		return
	}

	back, paced := "timeout", "paced"
	for until := s.clock.Now().Add(schedFileWait); back != "failback" && s.clock.Now().Before(until); {
		if s.clock.Sleep(op.ctx, schedPoll) != nil {
			return
		}
		status, body, err := s.o.Viewer.Get(op.ctx, "/api/v1/streams/"+name+"/status")
		var in schedInputs
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &in) != nil {
			continue // a reading that failed is no reading
		}
		if in.Active == 0 {
			back = "failback"
		}
		for _, stat := range in.Stats {
			if stat.Index == 0 && stat.State == "standby" && stat.Kbps > 2*s.o.ShortKbps {
				paced = "failed"
			}
		}
	}
	s.edit(op, []string{name}, "failback", back)
	s.edit(op, []string{name}, "paced", paced)
}

// listed reports whether the server's status lists a stream; err when the
// status could not be read.
func (s *Scheduler) listed(op *schedOp, name string) (bool, error) {
	status, body, err := s.o.Viewer.Get(op.ctx, "/api/v1/status")
	if err == nil && status != http.StatusOK {
		err = &APIError{Op: "read the status", Kind: clientStatusKind(status), Status: status}
	}
	if err != nil {
		return false, err
	}
	var list struct {
		Streams []struct {
			Name string `json:"name"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return false, &APIError{Op: "read the status", Kind: "parse", Status: status, cause: err}
	}
	for _, st := range list.Streams {
		if st.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// runtimeChurn runs a publisher, which makes a runtime stream, and waits
// for the server to reap that stream after the publisher's stop. Its end
// event holds the seconds from the stop to the first status without the
// stream, read once a second.
func (s *Scheduler) runtimeChurn(op *schedOp) {
	every := max(op.row.every, 1)
	n := int((s.clock.Now().UnixNano() / int64(every)) % schedPublishers)
	name := "soakrt-c" + strconv.Itoa(n)
	op.end.Expect, op.end.Got = "reaped", "listed"
	run := s.scaled(soak.PublisherRun)
	s.perturb(op, func() error { return s.o.Sources.RunFor(n, run) }).wait(op.ctx)
	if op.ctx.Err() != nil {
		return
	}
	stop := s.clock.Now()
	// A publisher that ran its time has made its stream, which the server
	// keeps for a while yet: a status without it is no reaped stream but one
	// that never was. A run that a speed made too short may have made none.
	if run >= schedMadeIn {
		got := "listed"
		if listed, err := s.listed(op, name); err != nil {
			got = schedKind(err)
		} else if !listed {
			got = "missing"
		}
		s.edit(op, nil, "listed", got)
	}
	for {
		if s.clock.Sleep(op.ctx, schedPoll) != nil {
			return
		}
		listed, err := s.listed(op, name)
		op.end.Value = s.clock.Now().Sub(stop).Seconds()
		if err == nil && !listed {
			op.end.Got = "reaped"
			return
		}
		if op.end.Value >= schedReapWait.Seconds() {
			return
		}
	}
}
