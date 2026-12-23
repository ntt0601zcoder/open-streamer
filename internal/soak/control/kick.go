package control

import (
	"strconv"
	"strings"
	"time"
)

// What session-kick is made of. No speed divides it: the hold after a kick
// is the server's. schedRefusedAt is also longer than the 30 s for which
// the server keeps an HLS session that nobody asks for, which the check of
// the stream's player relies on.
const (
	schedKickRow    = "out-abr-sw"     // the player row whose stream the victim plays
	schedKickPrefix = "soak-kick-"     // the ID of a victim's token, with its number
	schedTokenTTL   = 3 * time.Minute  // of that token: longer than the checks, so that a refusal is the kick's
	schedVictimFor  = 20 * time.Second // the victim plays this long, unless it is kicked
	schedFindIn     = 10 * time.Second // its session is listed within this
	schedRefusedAt  = 55 * time.Second // a kicked token is refused for 60 s: asked at once, and this long after
	schedRetryFor   = 2 * time.Second  // a session that should be refused plays this long when it is not
)

// sessionKick opens a session with a token of its own, kicks that session
// and no other, and asks that the token is refused afterwards while the
// player of the same stream, with its own token, goes on.
func (s *Scheduler) sessionKick(op *schedOp) {
	stream := []string{schedMarkStream}
	s.mu.Lock()
	s.kicks++
	id := schedKickPrefix + strconv.Itoa(s.kicks)
	s.mu.Unlock()
	token, expiry, err := s.o.Editor.Mint(op.ctx, schedMarkStream, id, schedTokenTTL)
	if err != nil {
		s.edit(op, stream, "ok", schedKind(err))
		return
	}
	if s.o.Guard != nil {
		s.o.Guard.Add(token, expiry)
	}
	victim := s.crew.spawn(func() { _ = s.o.Players.Hold(op.ctx, schedKickRow, token, schedVictimFor) })
	defer victim.wait(op.ctx)

	// The victim is the session with this token's ID: never one of a player.
	session := ""
	for until := s.clock.Now().Add(schedFindIn); session == "" && s.clock.Now().Before(until); {
		if s.clock.Sleep(op.ctx, schedPoll) != nil {
			return
		}
		session, _, _ = s.sessions(op, id)
	}
	if session == "" {
		s.edit(op, stream, "ok", "no-session")
		return
	}
	err = s.o.Editor.Kick(op.ctx, session)
	s.edit(op, stream, "ok", schedDone(err))
	if err != nil {
		return
	}

	kicked := s.clock.Now()
	refused := "refused"
	ask := func() {
		if s.o.Players.Hold(op.ctx, schedKickRow, token, schedRetryFor) == nil {
			refused = "played"
		}
	}
	ask()
	if s.sleepUntil(op.ctx, kicked.Add(schedRefusedAt)) != nil {
		return
	}
	ask()
	again, players, err := s.sessions(op, id)
	if again != "" {
		refused = "played"
	}
	s.edit(op, stream, "refused", refused)

	// The stream's player, with a token of its own, went on. The server
	// forgets an HLS session 30 s after its last request that it served, so
	// one that is listed now was served after the kick; a kick that held the
	// player too would have left none. Which session it is does not count: a
	// player that took its next token meanwhile has a new one.
	played := "no-session"
	switch {
	case err != nil:
		played = schedKind(err)
	case players > 0:
		played = "played"
	}
	s.edit(op, stream, "played", played)
}

// sessions reads the sessions route: the ID of the play session with a
// token's ID, "" without one, and how many other play sessions of that
// stream have a token that is no victim's, which are its players'.
func (s *Scheduler) sessions(op *schedOp, tokenID string) (session string, players int, err error) {
	list, err := s.o.Viewer.Sessions(op.ctx)
	if err != nil {
		return "", 0, err
	}
	for _, se := range list {
		switch {
		case se.Stream != schedMarkStream || se.Direction != "play" || se.TokenID == "":
		case se.TokenID == tokenID:
			session = se.ID
		case !strings.HasPrefix(se.TokenID, schedKickPrefix):
			players++
		}
	}
	return session, players, nil
}
