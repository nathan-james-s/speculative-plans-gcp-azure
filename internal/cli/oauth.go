package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// This file is the OAuth 2.0 public-client machinery shared by the Entra (Azure
// host) and Google (GCP host) sign-in flows: the authorization code flow with PKCE
// on a loopback redirect (RFC 8252, RFC 7636), the device authorization grant
// (RFC 8628), and refresh. Tokens never reach a log, an error message, or the
// terminal: errors carry only the server's error code and description.

const (
	// loginTimeout bounds how long the loopback listener waits for the browser.
	loginTimeout = 5 * time.Minute
	// maxTokenResponse caps a token endpoint response.
	maxTokenResponse = 1 << 20
)

// oauthClient is one public client at one identity provider.
type oauthClient struct {
	http         *http.Client
	authURL      string
	tokenURL     string
	deviceURL    string // empty: the provider has no device flow for this client
	clientID     string
	clientSecret string // Google desktop clients only; not confidential (RFC 8252 §8.5)
	scopes       []string
	authParams   url.Values // extra authorization request parameters
	// redirectHost is the host name in the redirect URI. The listener always binds
	// 127.0.0.1, which is also what the public clients register.
	redirectHost string
	// scopeOnToken sends the scope on token requests too (Entra v2 wants it).
	scopeOnToken bool

	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

// tokenResponse is a token endpoint's answer.
type tokenResponse struct {
	AccessToken      string      `json:"access_token"`
	IDToken          string      `json:"id_token"`
	RefreshToken     string      `json:"refresh_token"`
	ExpiresIn        json.Number `json:"expires_in"`
	Error            string      `json:"error"`
	ErrorDescription string      `json:"error_description"`
}

// expiresAt is when the access token expires, from expires_in.
func (t tokenResponse) expiresAt(now time.Time) time.Time {
	n, err := strconv.ParseInt(t.ExpiresIn.String(), 10, 64)
	if err != nil || n <= 0 {
		n = 300 // unknown: treat as short-lived
	}
	return now.Add(time.Duration(n) * time.Second)
}

// oauthError is an error answer from the provider. It never holds a token.
type oauthError struct {
	Op          string
	Code        string
	Description string
}

func (e *oauthError) Error() string {
	msg := fmt.Sprintf("%s: %s", e.Op, e.Code)
	if e.Description != "" {
		msg += ": " + e.Description
	}
	return msg
}

// randomToken returns n random bytes, base64url-encoded without padding.
func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// pkceChallenge is the S256 code challenge for a verifier.
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// loopback runs the authorization code flow with PKCE. It listens on 127.0.0.1
// only, opens the browser at the authorization URL (and prints it, in case the
// browser does not open), and accepts exactly one redirect carrying the state it
// sent. A redirect with any other state ends the sign-in: it is a request this
// process did not start.
func (o *oauthClient) loopback(ctx context.Context, open func(string) error, notify io.Writer) (tokenResponse, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return tokenResponse{}, fmt.Errorf("starting the sign-in listener on 127.0.0.1: %w", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	redirect := fmt.Sprintf("http://%s:%d", o.redirectHost, port)

	state, err := randomToken(32)
	if err != nil {
		return tokenResponse{}, err
	}
	verifier, err := randomToken(48) // 64 characters, within RFC 7636's 43-128
	if err != nil {
		return tokenResponse{}, err
	}
	q := url.Values{
		"client_id":             {o.clientID},
		"response_type":         {"code"},
		"redirect_uri":          {redirect},
		"scope":                 {strings.Join(o.scopes, " ")},
		"state":                 {state},
		"code_challenge":        {pkceChallenge(verifier)},
		"code_challenge_method": {"S256"},
	}
	for k, v := range o.authParams {
		q[k] = v
	}
	authURL := o.authURL + "?" + q.Encode()

	type outcome struct {
		code string
		err  error
	}
	done := make(chan outcome, 1)
	finish := func(oc outcome) {
		select {
		case done <- oc:
		default: // only the first redirect counts
		}
	}
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			v := r.URL.Query()
			if r.URL.Path != "/" || (v.Get("state") == "" && v.Get("code") == "" && v.Get("error") == "") {
				http.NotFound(w, r) // e.g. /favicon.ico
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if subtle.ConstantTimeCompare([]byte(v.Get("state")), []byte(state)) != 1 {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintln(w, "Sign-in refused: this response does not belong to the sign-in that iac started.")
				finish(outcome{err: errors.New("the sign-in response carried the wrong state, so it was refused; run `iac login` again")})
				return
			}
			if e := v.Get("error"); e != "" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintln(w, "Sign-in failed. Return to the terminal for details.")
				finish(outcome{err: &oauthError{Op: "signing in", Code: sanitize(e), Description: truncate(sanitize(firstLine(v.Get("error_description"))), 300)}})
				return
			}
			if v.Get("code") == "" {
				w.WriteHeader(http.StatusBadRequest)
				finish(outcome{err: errors.New("the sign-in response had no authorization code")})
				return
			}
			fmt.Fprintln(w, "Signed in. You can close this tab and return to the terminal.")
			finish(outcome{code: v.Get("code")})
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	fmt.Fprintf(notify, "Opening the browser to sign in. If it does not open, visit:\n  %s\n", authURL)
	if err := open(authURL); err != nil {
		fmt.Fprintf(notify, "iac: could not open a browser (%v); open the URL above yourself.\n", err)
	}

	wait, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	var oc outcome
	select {
	case oc = <-done:
	case <-wait.Done():
		return tokenResponse{}, fmt.Errorf("no sign-in response from the browser: %w", wait.Err())
	}
	if oc.err != nil {
		return tokenResponse{}, oc.err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {oc.code},
		"redirect_uri":  {redirect},
		"client_id":     {o.clientID},
		"code_verifier": {verifier},
	}
	return o.token(ctx, "exchanging the authorization code", form)
}

// deviceResponse is a device authorization endpoint's answer.
type deviceResponse struct {
	DeviceCode      string      `json:"device_code"`
	UserCode        string      `json:"user_code"`
	VerificationURI string      `json:"verification_uri"`
	ExpiresIn       json.Number `json:"expires_in"`
	Interval        json.Number `json:"interval"`
	Message         string      `json:"message"`
}

// deviceCode runs the device authorization grant: it shows the user code, then
// polls the token endpoint, honouring authorization_pending and slow_down, until
// the user finishes, declines, or the code expires.
func (o *oauthClient) deviceCode(ctx context.Context, notify io.Writer) (tokenResponse, error) {
	if o.deviceURL == "" {
		return tokenResponse{}, errors.New("this sign-in has no device-code flow")
	}
	form := url.Values{"client_id": {o.clientID}, "scope": {strings.Join(o.scopes, " ")}}
	var dr deviceResponse
	if err := o.post(ctx, o.deviceURL, form, &dr); err != nil {
		return tokenResponse{}, err
	}
	if dr.DeviceCode == "" || dr.UserCode == "" || dr.VerificationURI == "" {
		return tokenResponse{}, errors.New("starting device-code sign-in: the response is incomplete")
	}
	expires, err := strconv.ParseInt(dr.ExpiresIn.String(), 10, 64)
	if err != nil || expires <= 0 {
		expires = 900
	}
	interval, err := strconv.ParseInt(dr.Interval.String(), 10, 64)
	if err != nil || interval <= 0 {
		interval = 5
	}
	deadline := o.now().Add(time.Duration(expires) * time.Second)
	fmt.Fprintf(notify, "To sign in, open %s and enter the code %s\n", sanitize(dr.VerificationURI), sanitize(dr.UserCode))

	poll := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {o.clientID},
		"device_code": {dr.DeviceCode},
	}
	wait := time.Duration(interval) * time.Second
	for {
		if err := o.sleep(ctx, wait); err != nil {
			return tokenResponse{}, err
		}
		if !o.now().Before(deadline) {
			return tokenResponse{}, errors.New("the device code expired before sign-in finished; run `iac login --device` again")
		}
		tr, err := o.token(ctx, "device-code sign-in", poll)
		var oe *oauthError
		switch {
		case err == nil:
			return tr, nil
		case errors.As(err, &oe) && oe.Code == "authorization_pending":
			continue
		case errors.As(err, &oe) && oe.Code == "slow_down":
			wait += 5 * time.Second // RFC 8628 §3.5
			continue
		case errors.As(err, &oe) && (oe.Code == "expired_token" || oe.Code == "code_expired"):
			return tokenResponse{}, errors.New("the device code expired before sign-in finished; run `iac login --device` again")
		default:
			return tokenResponse{}, err
		}
	}
}

// refresh redeems a refresh token.
func (o *oauthClient) refresh(ctx context.Context, refreshToken string) (tokenResponse, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {o.clientID},
	}
	return o.token(ctx, "refreshing the sign-in", form)
}

// token calls the token endpoint.
func (o *oauthClient) token(ctx context.Context, op string, form url.Values) (tokenResponse, error) {
	if o.scopeOnToken {
		form.Set("scope", strings.Join(o.scopes, " "))
	}
	if o.clientSecret != "" {
		form.Set("client_secret", o.clientSecret)
	}
	var tr tokenResponse
	if err := o.post(ctx, o.tokenURL, form, &tr); err != nil {
		var oe *oauthError
		if errors.As(err, &oe) {
			oe.Op = op
		}
		return tr, err
	}
	return tr, nil
}

// post sends a form and decodes the JSON answer. An error answer becomes an
// oauthError with only the error code and description.
func (o *oauthClient) post(ctx context.Context, endpoint string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := o.http.Do(req)
	if err != nil {
		return fmt.Errorf("calling the identity provider: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse))
	if err != nil {
		return fmt.Errorf("reading the identity provider's answer: %w", err)
	}
	var e struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &e)
	if e.Error != "" {
		return &oauthError{Op: "signing in", Code: truncate(sanitize(e.Error), 100), Description: truncate(sanitize(firstLine(e.ErrorDescription)), 300)}
	}
	if resp.StatusCode != http.StatusOK {
		return &oauthError{Op: "signing in", Code: "http_" + strconv.Itoa(resp.StatusCode)}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("the identity provider's answer is not valid JSON")
	}
	return nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(strings.TrimSuffix(s, "\r"))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// realSleep waits for d or until ctx ends.
func realSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// jwtExpiry reads the exp claim of a JWT without verifying it. It is used only to
// decide when to fetch a new token, never to trust one.
func jwtExpiry(tok string) (time.Time, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var c struct {
		Exp json.Number `json:"exp"`
	}
	if json.Unmarshal(payload, &c) != nil {
		return time.Time{}, false
	}
	n, err := c.Exp.Int64()
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	return time.Unix(n, 0), true
}
