package connections

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func (r *Runtime) gcpSAImpersonationToken(ctx context.Context, tenant, ref string, id Identity) (string, error) {
	now := time.Now().UTC()
	scopes := append([]string(nil), id.Scopes...)
	if len(scopes) == 0 {
		scopes = []string{defaultGCPScope}
	}

	var baseToken string
	var err error
	if id.TokenEnv != "" {
		baseToken = os.Getenv(id.TokenEnv)
		if baseToken == "" {
			return "", fmt.Errorf("operator base credential unavailable")
		}
	} else {
		baseScopes := append([]string(nil), id.BaseScopes...)
		if len(baseScopes) == 0 {
			baseScopes = []string{defaultGCPScope}
		}
		baseToken, err = r.gcpADCToken(ctx, tenant, ref, baseScopes)
		if err != nil {
			return "", err
		}
	}

	lifetime := id.TokenLifetime
	if lifetime == "" {
		lifetime = defaultIAMTokenLifetime
	}
	key := tokenCacheKey(append([]string{tenant, ref, id.ServiceAccountEmail, lifetime, sha256Hex(baseToken)}, scopes...)...)
	if r.impersonatedTokens != nil {
		if tok, ok := r.impersonatedTokens.get(key, now); ok {
			return tok, nil
		}
	}

	iamURL := id.IAMCredentialsURL
	if iamURL == "" {
		iamURL = defaultIAMCredentialsURL
	}
	token, exp, err := generateIAMAccessToken(ctx, r.httpClient(), iamURL, baseToken, id.ServiceAccountEmail, id.Delegates, scopes, lifetime, r.maxTokenResponseBytes())
	if err != nil {
		return "", err
	}
	if r.impersonatedTokens != nil {
		r.impersonatedTokens.put(key, token, exp, exp, now)
	}
	return token, nil
}

const defaultIAMTokenLifetime = "3600s"

func generateIAMAccessToken(ctx context.Context, client *http.Client, iamCredentialsURL, baseToken, serviceAccountEmail string, delegates, scopes []string, lifetime string, maxRespBytes int64) (string, time.Time, error) {
	if serviceAccountEmail == "" {
		return "", time.Time{}, fmt.Errorf("service account email required for impersonation")
	}
	if len(scopes) == 0 {
		scopes = []string{defaultGCPScope}
	}
	if lifetime == "" {
		lifetime = defaultIAMTokenLifetime
	}
	if maxRespBytes <= 0 {
		maxRespBytes = maxTokenResponseBytes
	}
	endpoint := strings.TrimRight(iamCredentialsURL, "/") + "/v1/projects/-/serviceAccounts/" + url.PathEscape(serviceAccountEmail) + ":generateAccessToken"

	reqBody := struct {
		Delegates []string `json:"delegates,omitempty"`
		Scope     []string `json:"scope"`
		Lifetime  string   `json:"lifetime"`
	}{
		Delegates: delegates,
		Scope:     scopes,
		Lifetime:  lifetime,
	}
	encoded, err := json.Marshal(reqBody)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("encode IAM impersonation request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("invalid IAM impersonation request")
	}
	req.Header.Set("Authorization", "Bearer "+baseToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("IAM generateAccessToken request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", time.Time{}, fmt.Errorf("IAM generateAccessToken returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes+1))
	if err != nil || int64(len(body)) > maxRespBytes {
		return "", time.Time{}, fmt.Errorf("IAM generateAccessToken response invalid or too large")
	}
	var doc struct {
		AccessToken string `json:"accessToken"`
		ExpireTime  string `json:"expireTime"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", time.Time{}, fmt.Errorf("invalid IAM generateAccessToken response")
	}
	if doc.AccessToken == "" || doc.ExpireTime == "" {
		return "", time.Time{}, fmt.Errorf("IAM generateAccessToken response missing token or expireTime")
	}
	exp, err := time.Parse(time.RFC3339Nano, doc.ExpireTime)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("invalid IAM generateAccessToken expireTime")
	}
	exp = exp.UTC()
	if !exp.After(time.Now().UTC()) {
		return "", time.Time{}, fmt.Errorf("impersonated token is already expired")
	}
	return doc.AccessToken, exp, nil
}
