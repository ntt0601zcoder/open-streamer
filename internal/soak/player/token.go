package player

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// token is a minted play token.
type token struct {
	value          string
	minted, expiry time.Time
}

// renewAt is when a token is minted again: at 75 % of its life.
func renewAt(minted, expiry time.Time) time.Time {
	return minted.Add(expiry.Sub(minted) / 4 * 3)
}

// mint asks the target for a token, within its read timeout.
func (t Target) mint(ctx context.Context) (token, error) {
	ctx, cancel := context.WithTimeout(ctx, t.ReadTimeout)
	defer cancel()
	now := time.Now()
	value, expiry, err := t.Token(ctx)
	if err != nil {
		return token{}, fmt.Errorf("player: token: %w", err)
	}
	return token{value: value, minted: now, expiry: expiry}, nil
}

// refused marks an end that the token's expiry explains: a refusal, or the
// server closing the session, once it has passed.
func (k token) refused(err error) error {
	if k.value == "" || k.expiry.IsZero() || time.Now().Before(k.expiry) {
		return err
	}
	switch Category(err) {
	case "http-4xx", "refused", "eof":
		return fmt.Errorf("%w: %w", errTokenExpired, err)
	}
	return err
}

// address returns the URL of the next session with a token in it, the one
// minted ahead when there is one that still has its time.
func (p *player) address(ctx context.Context) (string, token, error) {
	if p.t.Token == nil {
		return p.t.URL, token{}, nil
	}
	p.mu.Lock()
	tok := p.minted
	p.minted = token{}
	p.mu.Unlock()
	if tok.value == "" || !tok.expiry.IsZero() && time.Now().After(renewAt(tok.minted, tok.expiry)) {
		var err error
		if tok, err = p.t.mint(ctx); err != nil {
			return "", token{}, err
		}
	}
	address, err := withToken(p.t.URL, tok.value)
	return address, tok, err
}

// mintAhead mints the next token at 75 % of tok's life, trying again until
// it has one, and then ends the session, so that the next one starts with
// it. While it has none the session plays on.
func (p *player) mintAhead(ctx context.Context, cancel context.CancelCauseFunc, tok token) {
	again := min(mintAgain, tok.expiry.Sub(tok.minted)/10)
	sleep(ctx, time.Until(renewAt(tok.minted, tok.expiry)))
	for ctx.Err() == nil {
		next, err := p.t.mint(ctx)
		if err == nil {
			p.mu.Lock()
			p.minted = next
			p.mu.Unlock()
			cancel(errReminted)
			return
		}
		sleep(ctx, max(again, minPoll))
	}
}

// withToken puts a play token where the server looks for it: in the query of
// an http, rtmp or rtsp address, and over SRT behind the path in the stream
// ID. Its errors never quote the address.
func withToken(raw, tok string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("player: token: invalid URL")
	}
	pair := "token=" + url.QueryEscape(tok)
	if u.Scheme != "srt" {
		if u.RawQuery != "" {
			pair = u.RawQuery + "&" + pair
		}
		u.RawQuery = pair
		return u.String(), nil
	}
	q := u.Query()
	id, sep := q.Get("streamid"), "?"
	if strings.Contains(id, "?") {
		sep = "&"
	}
	q.Set("streamid", id+sep+pair)
	u.RawQuery = q.Encode()
	return u.String(), nil
}
