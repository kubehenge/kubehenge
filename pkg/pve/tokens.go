package pve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// APIToken is one of a user's own Proxmox VE API tokens, as it is listed: never its secret.
type APIToken struct {
	Name    string
	Comment string
	// Expire is the Unix time the token stops working, 0 for never.
	Expire int64
	// PrivSep is true while the token holds only the privileges granted to it, not its user's.
	PrivSep bool
}

func tokensPath(userid string) string {
	return "/access/users/" + url.PathEscape(userid) + "/token"
}

// ListTokens lists the API tokens of userid. Proxmox VE lets a user manage their own tokens with no
// privilege, and refuses it to a token. An absent user is an error IsNoSuchUser tells.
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

// CreateToken makes an API token of userid and returns its ID, user@realm!name, and its secret,
// which Proxmox VE shows once. expire is a Unix time, 0 for never.
func (a *Accounts) CreateToken(ctx context.Context, t *Ticket, userid, name, comment string, expire int64, privsep bool) (string, string, error) {
	form := url.Values{"comment": {comment}, "expire": {strconv.FormatInt(expire, 10)}, privsepField: {strconv.FormatBool(privsep)}}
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

// DeleteToken deletes the API token name of userid.
func (a *Accounts) DeleteToken(ctx context.Context, t *Ticket, userid, name string) error {
	if err := a.send(ctx, t, http.MethodDelete, tokensPath(userid)+"/"+url.PathEscape(name), nil, nil); err != nil {
		return fmt.Errorf("deleting the API token %s of %s: %w", name, userid, err)
	}
	return nil
}
