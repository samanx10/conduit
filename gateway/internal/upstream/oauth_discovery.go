package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const oauthTimeout = 10 * time.Second

type oauthRegistration struct {
	Issuer, Authorization, Token, Revoke             string
	ClientID, ClientSecret, AuthMethod, RevokeMethod string
	Resource, Redirect, Scope                        string
	RequireIssuer                                    bool
}

func (s *Service) oauthURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || len(raw) > 2048 ||
		(u.Scheme != "https" && !(s.guard.AllowAll && u.Scheme == "http" && localOAuthHost(u.Hostname()))) {
		return nil, errors.New("unsafe OAuth endpoint")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !s.oauthGuard.Allows(ip) {
		return nil, errors.New("blocked OAuth endpoint")
	}
	return u, nil
}

func localOAuthHost(host string) bool {
	addr, err := netip.ParseAddr(host)
	return host == "localhost" || (err == nil && addr.IsLoopback())
}

func (s *Service) browserEndpoint(ctx context.Context, raw string) (*url.URL, error) {
	u, err := s.oauthURL(raw)
	if err != nil {
		return nil, err
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil || len(addresses) == 0 {
		return nil, errors.New("authorization host could not be resolved")
	}
	for _, ip := range addresses {
		if !s.oauthGuard.Allows(ip) {
			return nil, errors.New("blocked authorization host")
		}
	}
	return u, nil
}

func (s *Service) discoverOAuth(ctx context.Context, resource string) (*oauthex.AuthServerMeta, string, error) {
	r, err := s.oauthURL(resource)
	if err != nil {
		return nil, "", invalid("OAuth requires a supported HTTPS MCP server URL.")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*oauthTimeout)
	defer cancel()
	var metadataURL, scope string
	probe, err := http.NewRequestWithContext(ctx, http.MethodPost, resource, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"conduit","version":"1"}}}`))
	if err != nil {
		return nil, "", invalid("The MCP server URL is invalid.")
	}
	probe.Header.Set("Accept", "application/json, text/event-stream")
	probe.Header.Set("Content-Type", "application/json")
	if res, err := s.oauthHTTP.Do(probe); err == nil {
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			challenges, _ := oauthex.ParseWWWAuthenticate(res.Header.Values("WWW-Authenticate"))
			for _, c := range challenges {
				if c.Scheme == "bearer" {
					metadataURL, scope = c.Params["resource_metadata"], c.Params["scope"]
					break
				}
			}
		}
		_ = res.Body.Close()
	}
	base := r.Scheme + "://" + r.Host
	candidates := []string{metadataURL, base + "/.well-known/oauth-protected-resource" + strings.TrimSuffix(r.EscapedPath(), "/"), base + "/.well-known/oauth-protected-resource"}
	var prm *oauthex.ProtectedResourceMetadata
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		if _, err = s.oauthURL(candidate); err != nil {
			return nil, "", invalid("The MCP server advertised a blocked OAuth metadata URL.")
		}
		prm, err = oauthex.GetProtectedResourceMetadata(ctx, candidate, resource, s.oauthHTTP)
		if err == nil && prm != nil {
			break
		}
	}
	if prm == nil || len(prm.AuthorizationServers) == 0 {
		return nil, "", invalid("The MCP server did not publish usable OAuth resource metadata.")
	}
	if len(prm.BearerMethodsSupported) > 0 && !slices.Contains(prm.BearerMethodsSupported, "header") {
		return nil, "", invalid("The MCP server must accept bearer tokens in the Authorization header.")
	}
	if scope == "" {
		scope = strings.Join(prm.ScopesSupported, " ")
	}
	if len(scope) > 4096 || strings.ContainsAny(scope, "\r\n\x00") {
		return nil, "", invalid("The MCP server advertised invalid OAuth scopes.")
	}
	for _, issuer := range prm.AuthorizationServers[:min(len(prm.AuthorizationServers), 3)] {
		u, err := s.oauthURL(issuer)
		if err != nil || u.RawQuery != "" {
			continue
		}
		host := u.Scheme + "://" + u.Host
		path := strings.TrimSuffix(u.EscapedPath(), "/")
		for _, metadata := range []string{
			host + "/.well-known/oauth-authorization-server" + path, host + "/.well-known/openid-configuration" + path,
			host + path + "/.well-known/openid-configuration",
		} {
			m, err := oauthex.GetAuthServerMeta(ctx, metadata, issuer, s.oauthHTTP)
			if err != nil || m == nil {
				continue
			}
			if !slices.Contains(m.CodeChallengeMethodsSupported, "S256") ||
				(len(m.ResponseTypesSupported) > 0 && !slices.Contains(m.ResponseTypesSupported, "code")) {
				continue
			}
			if !s.validOAuthMetadata(m) {
				continue
			}
			return m, scope, nil
		}
	}
	return nil, "", invalid("No OAuth issuer advertised usable authorization endpoints and PKCE S256.")
}

func (s *Service) validOAuthMetadata(m *oauthex.AuthServerMeta) bool {
	if m.AuthorizationEndpoint == "" || m.TokenEndpoint == "" {
		return false
	}
	for _, endpoint := range []string{m.AuthorizationEndpoint, m.TokenEndpoint, m.RegistrationEndpoint, m.RevocationEndpoint} {
		if endpoint != "" {
			if _, err := s.oauthURL(endpoint); err != nil {
				return false
			}
		}
	}
	return true
}

func authMethod(secret string, methods []string) string {
	if secret == "" {
		if len(methods) == 0 || slices.Contains(methods, "none") {
			return "none"
		}
		return ""
	}
	if len(methods) == 0 || slices.Contains(methods, "client_secret_basic") {
		return "client_secret_basic"
	}
	if slices.Contains(methods, "client_secret_post") {
		return "client_secret_post"
	}
	return ""
}

func (s *Service) registerOAuth(ctx context.Context, m *oauthex.AuthServerMeta, r *oauthRegistration) error {
	if m.RegistrationEndpoint == "" {
		return invalid("This provider requires a registered OAuth client. Enter its client ID and any client secret.")
	}
	method := authMethod("", m.TokenEndpointAuthMethodsSupported)
	if method == "" {
		method = authMethod("required", m.TokenEndpointAuthMethodsSupported)
	}
	if method == "" {
		return invalid("This OAuth issuer requires an unsupported client authentication method.")
	}
	req := &oauthex.ClientRegistrationMetadata{
		ClientName: "Conduit", RedirectURIs: []string{r.Redirect}, TokenEndpointAuthMethod: method,
		GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"},
	}
	got, err := oauthex.RegisterClient(ctx, m.RegistrationEndpoint, req, s.oauthHTTP)
	if err != nil || got == nil || got.ClientID == "" {
		return invalid("Automatic OAuth client registration failed. Enter a registered client ID and any client secret.")
	}
	if len(got.RedirectURIs) > 0 && !slices.Contains(got.RedirectURIs, r.Redirect) {
		return invalid("The OAuth issuer registered a different callback URL.")
	}
	gotMethod := got.TokenEndpointAuthMethod
	if gotMethod == "" {
		gotMethod = method
	}
	if gotMethod != method || (method != "none" && got.ClientSecret == "") {
		return invalid("The OAuth issuer registered an unsupported client authentication method.")
	}
	r.ClientID, r.ClientSecret, r.AuthMethod = got.ClientID, got.ClientSecret, method
	return nil
}

func decodeOAuthJSON(res *http.Response, out any) error {
	defer res.Body.Close()
	return json.NewDecoder(&capped{ReadCloser: res.Body, left: 1 << 20}).Decode(out)
}
