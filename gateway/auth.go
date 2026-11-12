package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Shared auth for upstreams (docs/EGRESS-GATEWAY.md, "The upstream model"). An upstream that needs nothing on its requests (TAB, the silks hosts) or is
// let in by our address (the Data-DigiAPI, Sky's track list) has no Authorizer at all: that is its "no auth" and "by address". An upstream that sends a
// bearer token uses bearerAuth, in one of two ways:
//   - a fixed token from its settings (RAS_TOKEN, BETMAKERS_TOKEN: a public DEMO token, or one the provider issued), sent as it is;
//   - OAuth 2 client credentials: a token fetched from the provider's sign-in server with the account's client ID and secret
//     (grant_type=client_credentials), kept until tokenRenewBefore its expiry and fetched again, one fetch at a time.
// Providers differ in how the client proves who it is to the sign-in server: Racing and Sports takes the ID and secret in the form body, BetMakers as
// HTTP Basic auth with a scope. Those are the two clientAuth styles. The token is only ever sent in a header, never in a URL, a log line or an error.

// clientAuth is how the client ID and secret are presented to the sign-in server.
type clientAuth int

const (
	clientAuthInBody clientAuth = iota // client_id and client_secret as form fields (RFC 6749 2.3.1, the alternative form)
	clientAuthBasic                    // HTTP Basic auth with the ID and secret (RFC 6749 2.3.1, the usual form)
)

// oauthClient is one provider's client-credentials settings.
type oauthClient struct {
	label    string     // how errors name the provider ("RAS", "BetMakers"); never the ID or secret
	tokenURL string     // the sign-in server's token endpoint
	clientID string     // the account's client ID
	secret   string     // the account's client secret
	scope    string     // the scope to ask for; empty: none sent
	style    clientAuth // how the ID and secret are sent
}

var (
	tokenRenewBefore = time.Minute      // a token this close to its expiry is renewed before use, so a request never goes out with one about to lapse
	tokenFresh       = 30 * time.Second // a refusal of a token fetched this recently is the account's answer, not an expired token
)

// bearerAuth gives an upstream's bearer token: a fixed one, or one it fetches and renews with client credentials (see above).
type bearerAuth struct {
	fixed  string
	oauth  oauthClient
	client *http.Client

	mu      sync.Mutex
	tok     string
	expires time.Time
	got     time.Time
}

// newBearerAuth returns nil unless it has a fixed token, or a token URL (http or https), a client ID and a secret. A fixed token wins over client settings.
func newBearerAuth(fixed string, oc oauthClient) *bearerAuth {
	if fixed = strings.TrimSpace(fixed); fixed != "" {
		return &bearerAuth{fixed: fixed, oauth: oauthClient{label: oc.label}}
	}
	u, err := url.Parse(strings.TrimSpace(oc.tokenURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || oc.clientID == "" || oc.secret == "" {
		return nil
	}
	oc.tokenURL = u.String()
	return &bearerAuth{oauth: oc, client: newAPIClient()}
}

// mode says how the token is got, for the start-up line and the status (never the token or the secret).
func (a *bearerAuth) mode() string {
	if a.fixed != "" {
		return "fixed token"
	}
	return "client " + a.oauth.clientID
}

// authorize puts the bearer token on a request.
func (a *bearerAuth) authorize(ctx context.Context, req *http.Request) error {
	tok, err := a.token(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	return nil
}

func (a *bearerAuth) token(ctx context.Context) (string, error) {
	if a.fixed != "" {
		return a.fixed, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock() // one fetch at a time; the others wait for it and use its token
	if a.tok != "" && time.Until(a.expires) > tokenRenewBefore {
		return a.tok, nil
	}
	oc := a.oauth
	form := url.Values{"grant_type": {"client_credentials"}}
	if oc.scope != "" {
		form.Set("scope", oc.scope)
	}
	if oc.style == clientAuthInBody {
		form.Set("client_id", oc.clientID)
		form.Set("client_secret", oc.secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, oc.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	if oc.style == clientAuthBasic {
		req.SetBasicAuth(oc.clientID, oc.secret)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent) // RAS's sign-in server is behind Cloudflare, which refuses some clients' default names (error 1010)
	resp, err := a.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s sign-in: %w", oc.label, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("%s sign-in: %w", oc.label, err)
	}
	if resp.StatusCode != http.StatusOK {
		// A sign-in server's error is an OAuth error code and description ("invalid_client"); it does not repeat the secret.
		return "", fmt.Errorf("%s sign-in: %s: %s", oc.label, resp.Status, describeErrorBody(body))
	}
	var t struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	if json.Unmarshal(body, &t) != nil || t.Token == "" || t.Expires <= 0 {
		return "", errors.New(oc.label + " sign-in: the answer has no access_token and expires_in")
	}
	a.tok, a.got, a.expires = t.Token, time.Now(), time.Now().Add(time.Duration(t.Expires)*time.Second)
	return a.tok, nil
}

// drop forgets a fetched token, so the next request fetches a new one. It reports whether that is worth doing: not for a fixed token, nor for one
// fetched moments ago (the API is refusing the account, and asking again will not change that).
func (a *bearerAuth) drop() bool {
	if a.fixed != "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	had := a.tok != "" && time.Since(a.got) > tokenFresh
	a.tok = ""
	return had
}
