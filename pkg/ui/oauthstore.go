package ui

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/oauth"
)

// oauthGrants is the grants' store as the OAuth server sees it.
type oauthGrants struct{ s *Server }

// consentKey carries the consenting user from the consent page's request to Make.
type consentKey struct{}

func (o oauthGrants) Ready(ctx context.Context) error {
	if o.s.upgrading() {
		return errUpgrading
	}
	_, err := o.s.grants.Lost(ctx)
	return oauthError(err)
}

func (o oauthGrants) Make(ctx context.Context, c oauth.Client, answer json.RawMessage) (string, error) {
	u, ok := ctx.Value(consentKey{}).(user)
	if !ok {
		return "", errors.New("no user consented")
	}
	var req grantRequest
	if err := json.Unmarshal(answer, &req); err != nil {
		return "", fmt.Errorf("reading the consent: %w", err)
	}
	if !req.New {
		again, err := o.s.signedOutOf(ctx, person(u), c.ID, c.Name)
		if err != nil {
			return "", oauthError(err)
		}
		if again != nil {
			return again.ID, oauthError(o.s.grants.SetClient(ctx, again.ID, c.ID))
		}
	}
	g, _, err := o.s.connectAssistant(ctx, u, &req, assist.ByOAuth, c.ID)
	return g.ID, oauthError(err)
}

// signedOut reports whether a sign-in's tokens ended while the grant stayed.
func signedOut(g *assist.Grant) bool {
	var t oauth.Tokens
	return g.Made == assist.ByOAuth && json.Unmarshal(g.Tokens, &t) == nil && t.Client != "" && t.Refresh == ""
}

// signedOutOf is the person's assistant that this client is signed out of, if there is one.
func (s *Server) signedOutOf(ctx context.Context, person, client, name string) (*assist.Grant, error) {
	grants, err := s.grants.Grants(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // the store's error says it
	}
	for i := range grants {
		g := &grants[i]
		if g.Person == person && !g.Stopped && signedOut(g) && (g.Client == client || s.oauth.ClientName(g.Client) == name) {
			return g, nil
		}
	}
	return nil, nil //nolint:nilnil // none is no failure
}

// sameClient reports whether tokens were made for the grant's client, which they name by its hash.
func sameClient(g *assist.Grant, t *oauth.Tokens) bool {
	sum := sha256.Sum256([]byte(g.Client))
	return t.Client == base64.RawURLEncoding.EncodeToString(sum[:])
}

func (o oauthGrants) Grant(ctx context.Context, id string) (oauth.Grant, error) {
	g, err := o.ownGrant(ctx, id)
	if err != nil {
		return oauth.Grant{}, err
	}
	out := oauth.Grant{Ends: g.Ends, Stopped: g.Stopped}
	if len(g.Tokens) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(g.Tokens, &out.Tokens); err != nil {
		return oauth.Grant{}, fmt.Errorf("reading the grant's tokens: %w", err)
	}
	// A signed-out grant may be taken up by another registration of its client.
	if out.Tokens.Refresh != "" && !sameClient(g, &out.Tokens) {
		return oauth.Grant{}, oauth.ErrNoGrant
	}
	return out, nil
}

func (o oauthGrants) Save(ctx context.Context, id string, tokens *oauth.Tokens) error {
	g, err := o.ownGrant(ctx, id)
	if err != nil {
		return err
	}
	if !sameClient(g, tokens) {
		return oauth.ErrNoGrant
	}
	raw, err := json.Marshal(tokens)
	if err != nil {
		return fmt.Errorf("encoding the grant's tokens: %w", err)
	}
	if err := o.s.grants.SaveTokens(ctx, id, raw); err != nil {
		return oauthError(err)
	}
	if len(g.Tokens) == 0 {
		o.s.replaceEarlier(ctx, g)
	}
	return nil
}

// replaceEarlier ends the person's other live assistants of this very registration, once the new one
// holds tokens. Only a loopback client is known to be one program on one computer.
func (s *Server) replaceEarlier(ctx context.Context, made *assist.Grant) {
	if s.oauth == nil || !s.oauth.Loopback(made.Client) {
		return
	}
	grants, err := s.grants.Grants(ctx)
	for i := range grants {
		g := &grants[i]
		var t oauth.Tokens
		if g.ID == made.ID || g.Person != made.Person || g.Client != made.Client || g.Stopped ||
			json.Unmarshal(g.Tokens, &t) != nil || t.Refresh == "" {
			continue
		}
		_, err = s.grants.End(ctx, g.ID)
		if err = endingError(err); err != nil {
			break
		}
	}
	if err = endingError(err); err != nil {
		s.Log.WarnContext(ctx, "assistants: ending the connection replaced", "error", err)
	}
}

func (o oauthGrants) ProofKey(ctx context.Context, hashed [sha256.Size]byte) ([]byte, error) {
	key, err := o.s.grants.ProofKey(ctx, hashed)
	return key, oauthError(err)
}

// End leaves the Proxmox VE token, which only its owner's sign-in deletes: it shows as left over.
func (o oauthGrants) End(ctx context.Context, id string) error {
	_, err := o.s.grants.End(ctx, id)
	return endingError(err)
}

func (o oauthGrants) EndUnused(ctx context.Context, before time.Time) error {
	_, err := o.s.grants.EndUnused(ctx, before)
	return endingError(err)
}

func (o oauthGrants) ownGrant(ctx context.Context, id string) (*assist.Grant, error) {
	g, err := o.s.grants.Grant(ctx, id)
	if err == nil && g.Made != assist.ByOAuth {
		err = assist.ErrNoGrant
	}
	return g, oauthError(err)
}

// endingError is an ending's error: with its counter not kept, the grant has still ended.
func endingError(err error) error {
	if errors.Is(err, assist.ErrCounter) {
		return nil
	}
	return oauthError(err)
}

// oauthError names the store's errors as the OAuth server knows them.
func oauthError(err error) error {
	switch {
	case errors.Is(err, assist.ErrNoGrant):
		return oauth.ErrNoGrant
	case errors.Is(err, assist.ErrCounter):
		return fmt.Errorf("%w: %w", oauth.ErrUnrecorded, err)
	default:
		return err
	}
}
