package plugin

import (
	"errors"
	"net/http"
	"time"
)

const (
	FetchTimeout = time.Minute
	maxRedirects = 5
)

// Bounded is client with a time limit, which follows few redirects and none away from https.
func Bounded(client *http.Client) *http.Client {
	bounded := *client
	bounded.Timeout = FetchTimeout
	bounded.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return errors.New("too many redirects")
		}
		if via[0].URL.Scheme == schemeHTTPS && next.URL.Scheme != schemeHTTPS {
			return errors.New("a redirect leaves https")
		}
		return nil
	}
	return &bounded
}
