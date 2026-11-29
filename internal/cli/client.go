package cli

import (
	"errors"
	"io"
	"log/slog"
	"os"

	"github.com/voska/loby/internal/auth"
	"github.com/voska/loby/internal/client"
	"github.com/voska/loby/internal/errfmt"
)

var errNoAPIKey = errfmt.Wrap(errfmt.AuthRequired, errors.New("no Lob API key configured: run `loby auth login` or set LOB_API_KEY"))

// LobClient builds an authenticated Lob client from the active globals. Auth
// resolution follows --api-key > LOB_API_KEY > keyring(profile).
//
// Keyring open failures are surfaced unless flag/env satisfy auth on their
// own — a broken keychain should not silently masquerade as "no API key
// configured" because the recovery path is different (fix the keychain vs.
// run `auth login`).
func (g *Globals) LobClient() (*client.Client, error) {
	resolved, err := g.resolveAuth()
	if err != nil {
		if errors.Is(err, auth.ErrNotConfigured) {
			return nil, errNoAPIKey
		}
		return nil, err
	}
	return g.lobClient(resolved.Key), nil
}

func (g *Globals) resolveAuth() (auth.Resolved, error) {
	if g.APIKey != "" || os.Getenv("LOB_API_KEY") != "" {
		return auth.Resolve(g.APIKey, g.Profile, nil)
	}
	store, err := auth.Open()
	if err != nil {
		return auth.Resolved{}, err
	}
	return auth.Resolve(g.APIKey, g.Profile, store)
}

func (g *Globals) lobClient(key string, opts ...client.Option) *client.Client {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if g.Debug {
		logger = slog.New(slog.NewTextHandler(g.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return client.New(key, append(opts, client.WithLogger(logger))...)
}
