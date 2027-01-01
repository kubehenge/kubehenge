package pve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

type APIToken struct {
	Name    string
	Comment string
	Expire  int64
	PrivSep bool
}

func tokensPath(userid string) string {
	return "/access/users/" + url.PathEscape(userid) + "/token"
}

func (a *Accounts) ListTokens(ctx context.Context, t *Ticket, userid string) ([]APIToken, error) {
	var listed []struct {
		Name    string `json:"tokenid"`
		Comment string `json:"comment"`
		Expire  int64  `json:"expire"`
		PrivSep flag   `json:"privsep"`
	}
	if err := a.get(ctx, t, tokensPath(userid), &listed); err != nil {
		// Proxmox VE refuses all but root@pam the tokens of a user that does not exist, and says
		// that it does not only when asked for the user.
		if errors.Is(err, ErrForbidden) {
			var ignored any
			if readErr := a.get(ctx, t, "/access/users/"+url.PathEscape(userid), &ignored); IsNoSuchUser(readErr) {
				err = readErr
			}
		}
		return nil, fmt.Errorf("listing the API tokens of %s: %w", userid, err)
	}
	tokens := make([]APIToken, len(listed))
	for i, l := range listed {
		tokens[i] = APIToken{Name: l.Name, Comment: l.Comment, Expire: l.Expire, PrivSep: bool(l.PrivSep)}
	}
	return tokens, nil
}

const privsepField = "privsep"

func (a *Accounts) CreateToken(ctx context.Context, t *Ticket, userid, name, comment string, expire int64, privsep bool) (string, string, error) {
	form := url.Values{"comment": {comment}, "expire": {strconv.FormatInt(expire, 10)}, privsepField: {flag(privsep).param()}}
	var made struct {
		ID    string `json:"full-tokenid"`
		Value string `json:"value"`
	}
	if err := a.send(ctx, t, http.MethodPost, tokensPath(userid)+"/"+url.PathEscape(name), form, &made); err != nil {
		return "", "", fmt.Errorf("creating the API token %s of %s: %w", name, userid, err)
	}
	if made.ID == "" || made.Value == "" {
		return "", "", errors.New("proxmox VE returned no token")
	}
	return made.ID, made.Value, nil
}

func (a *Accounts) DeleteToken(ctx context.Context, t *Ticket, userid, name string) error {
	if err := a.send(ctx, t, http.MethodDelete, tokensPath(userid)+"/"+url.PathEscape(name), nil, nil); err != nil {
		return fmt.Errorf("deleting the API token %s of %s: %w", name, userid, err)
	}
	return nil
}
