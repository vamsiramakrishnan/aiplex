package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
)

// renewalTimeout bounds one renewal, the wait for other processes included.
const renewalTimeout = 20 * time.Second

var (
	// errSessionEnded is a session that only a new sign-in replaces.
	errSessionEnded = errors.New("your sign-in has ended")
	// errNoLoginDiscovery is a deployment that publishes no sign-in providers.
	errNoLoginDiscovery = errors.New("the deployment publishes no sign-in methods")
)

// gatewayClientID is this program to AIPlex's own OAuth server.
const gatewayClientID = "aiplex-cli"

// gatewayRenewal renews a session at AIPlex's own OAuth token endpoint, which
// the device flow signs in to.
func gatewayRenewal(baseURL string) *cliconfig.Renewal {
	return &cliconfig.Renewal{TokenEndpoint: strings.TrimRight(baseURL, "/") + "/oauth2/token", ClientID: gatewayClientID}
}

func newTokenEntry(accessToken, refreshTok string, expiresIn int, renewal *cliconfig.Renewal, now time.Time) *cliconfig.TokenEntry {
	entry := &cliconfig.TokenEntry{AccessToken: accessToken, TokenType: "bearer", ExpiresAt: tokenExpiry(accessToken, expiresIn, now).Format(time.RFC3339)}
	if refreshTok != "" {
		entry.RefreshToken, entry.Renewal = refreshTok, renewal
	}
	return entry
}

// currentSession returns the stored session of a context, renewed first when
// its token has expired or is about to. refused is a token that must not be
// returned again although it has time left ("" for none).
//
// One process renews at a time, and the others take its result. A provider may
// replace the refresh token on every use and end the session when it sees a
// used one again, so two renewals at once would sign the person out.
func currentSession(ctx context.Context, client *http.Client, name, baseURL string, now func() time.Time, refused string) (*cliconfig.TokenEntry, error) {
	entry, err := storedSession(name)
	if err != nil {
		return nil, err
	}
	if usable(entry, now(), refused) {
		return entry, nil
	}
	if entry.RefreshToken == "" {
		return unrenewed(entry, now(), refused, errSessionEnded)
	}
	unlock, err := cliconfig.LockCredentials(ctx)
	if err != nil {
		return unrenewed(entry, now(), refused, err)
	}
	defer unlock()
	if entry, err = storedSession(name); err != nil {
		return nil, err
	}
	if usable(entry, now(), refused) {
		return entry, nil // another process renewed it
	}
	renewed, err := renewSession(ctx, client, baseURL, entry, now())
	if err != nil {
		return unrenewed(entry, now(), refused, err)
	}
	creds, err := cliconfig.LoadCredentials()
	if err == nil {
		creds.SetToken(name, renewed)
		err = creds.Save()
	}
	if err != nil {
		// The token is good, but the next renewal will need a new sign-in.
		fmt.Fprintf(os.Stderr, "aiplex: the renewed sign-in could not be saved: %v\n", err)
	}
	return renewed, nil
}

// updateCredentials changes the stored credentials of this machine, one process
// at a time.
func updateCredentials(change func(*cliconfig.Credentials)) error {
	ctx, cancel := context.WithTimeout(context.Background(), renewalTimeout)
	defer cancel()
	return cliconfig.UpdateCredentials(ctx, change)
}

func storedSession(name string) (*cliconfig.TokenEntry, error) {
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		return nil, errors.New("cannot load stored credentials")
	}
	entry := creds.GetToken(name)
	if entry == nil || entry.AccessToken == "" {
		return nil, errors.New("no access token available")
	}
	return entry, nil
}

func usable(entry *cliconfig.TokenEntry, now time.Time, refused string) bool {
	exp := storedEntryExpiry(entry)
	return entry.AccessToken != refused && (exp.IsZero() || !now.After(exp.Add(-storedTokenRefreshSkew)))
}

// unrenewed keeps a token that could not be renewed for as long as it is valid.
func unrenewed(entry *cliconfig.TokenEntry, now time.Time, refused string, err error) (*cliconfig.TokenEntry, error) {
	exp := storedEntryExpiry(entry)
	if exp.IsZero() || now.Before(exp) {
		if entry.AccessToken != refused || entry.RefreshToken == "" {
			return entry, nil
		}
	}
	return nil, err
}

func renewSession(ctx context.Context, client *http.Client, baseURL string, entry *cliconfig.TokenEntry, now time.Time) (*cliconfig.TokenEntry, error) {
	renewal := entry.Renewal
	if renewal == nil {
		var err error
		if renewal, err = findRenewal(ctx, client, baseURL, entry.AccessToken); err != nil {
			return nil, err
		}
	}
	token, refresh, expiresIn, err := exchangeRefreshToken(ctx, client, renewal.TokenEndpoint, renewal.ClientID, entry.RefreshToken, renewal.TokenUse, now)
	if err != nil {
		return nil, err
	}
	return newTokenEntry(token, refresh, expiresIn, renewal, now), nil
}

// findRenewal finds out where a session of an older release was signed in: at
// the provider that issued its token, or at AIPlex with the device flow. A
// refresh token is not sent to anybody on a guess.
func findRenewal(ctx context.Context, client *http.Client, baseURL, accessToken string) (*cliconfig.Renewal, error) {
	if _, err := validateLoginEndpointURL(strings.TrimRight(baseURL, "/")+"/.well-known/aiplex-auth", "discovery"); err != nil {
		return nil, err
	}
	disc, err := discoverLoginMethods(ctx, client, baseURL)
	if err != nil && !errors.Is(err, errNoLoginDiscovery) {
		return nil, err
	}
	issuer := jwtIssuer(accessToken)
	var issued []identityplex.LoginProviderMethod
	for _, p := range disc.Providers {
		if isInteractiveLoginProvider(p) && p.Issuer == issuer {
			issued = append(issued, p)
		}
	}
	if len(issued) == 0 && fromDeviceFlow(accessToken) {
		return gatewayRenewal(baseURL), nil
	}
	if len(issued) != 1 {
		return nil, errSessionEnded
	}
	p := issued[0]
	return &cliconfig.Renewal{TokenEndpoint: p.TokenEndpoint, ClientID: p.ClientID, TokenUse: p.TokenUse, ProviderID: p.ProviderID}, nil
}

// fromDeviceFlow says whether AIPlex issued the token to this program: it
// names this client, or it names no issuer, which a company's token does.
func fromDeviceFlow(accessToken string) bool {
	claims := unverifiedClaims(accessToken)
	return claims.ClientID == gatewayClientID || claims.Iss == ""
}

// renewalError says whether signing in again helps.
func renewalError(t target) error {
	login := "aiplex login"
	if t.Context != "" {
		login += " --context " + shellQuoteArg(t.Context)
	}
	if errors.Is(t.RenewErr, errSessionEnded) {
		return newCLIError(exitAuth, errSessionEnded.Error(), "Sign in again with: "+login)
	}
	return newCLIError(exitAuth, "the access token has expired and could not be renewed: "+t.RenewErr.Error(), "Try again in a moment. If it goes on, sign in again with: "+login)
}
