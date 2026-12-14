package ingest

import "context"

// ParseDev is Parse, and HEAD's local file forms: a path without "://" and file://…?loop=&pace= (R-V7). For osdev
// and the tests that drive a pipeline or a reader; nothing else may reference it.
func ParseDev(rawURL string) (Spec, error) {
	p, err := parseURL(rawURL, true)
	if err != nil {
		return Spec{}, err
	}
	return p.spec, nil
}

// OpenDev is OpenInput with ParseDev's forms. A URL alone is OpenDev(ctx, Input{URL: u}, env).
func OpenDev(ctx context.Context, in Input, env Env) (Reader, error) {
	return openInput(ctx, in, env, true)
}
