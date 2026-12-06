package mcp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/openwiki/orchestrator/internal/db"
)

type mcpContextKey string

const callerContextKey = mcpContextKey("mcp_caller_identity")

// CallerIdentity represents the authenticated caller for an MCP request.
type CallerIdentity struct {
	UserID            string
	Role              string
	AuthorizedDomains []string
}

// WithCallerIdentity attaches caller identity to ctx.
func WithCallerIdentity(ctx context.Context, caller *CallerIdentity) context.Context {
	if caller == nil {
		return ctx
	}
	return context.WithValue(ctx, callerContextKey, caller)
}

// CallerFromContext extracts CallerIdentity from ctx (nil if unauthenticated).
func CallerFromContext(ctx context.Context) *CallerIdentity {
	if ctx == nil {
		return nil
	}
	if val, ok := ctx.Value(callerContextKey).(*CallerIdentity); ok {
		return val
	}
	return nil
}

// AuthorizeProjectAccess enforces visibility + business_domain RBAC for a project.
func AuthorizeProjectAccess(caller *CallerIdentity, proj *db.Project) bool {
	if proj == nil {
		return false
	}
	vis := strings.ToLower(strings.TrimSpace(proj.Visibility))
	if vis == "" {
		vis = "public"
	}
	if caller != nil && (caller.Role == "super_admin" || caller.Role == "admin") {
		return true
	}
	if vis == "public" {
		return true
	}
	if caller == nil {
		return false
	}
	if vis == "private" {
		return false
	}
	// vis == "domain"
	if strings.TrimSpace(proj.BusinessDomain) == "" {
		return false
	}
	for _, d := range caller.AuthorizedDomains {
		if strings.EqualFold(strings.TrimSpace(d), strings.TrimSpace(proj.BusinessDomain)) {
			return true
		}
	}
	return false
}

// IsProjectMemberWikiID validates that wikiID is empty, the project hub ID, or an active (non-ignored) member alias/id.
func IsProjectMemberWikiID(projectID string, repos []db.RepoWithAlias, wikiID string) bool {
	trimmed := strings.TrimSpace(wikiID)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(trimmed)
	if lower == strings.ToLower("proj-hub-"+projectID) || lower == strings.ToLower(projectID) {
		return true
	}
	for _, r := range repos {
		if strings.EqualFold(strings.TrimSpace(r.Role), "ignore") {
			continue
		}
		if strings.EqualFold(r.AliasName, trimmed) || strings.EqualFold(r.Name, trimmed) || strings.EqualFold(r.ID, trimmed) {
			return true
		}
	}
	return false
}

func (s *Server) authenticateHTTPRequest(r *http.Request, authRequired bool) (*CallerIdentity, bool) {
	// 1. Check Bearer MCP Token
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
		rawToken := strings.TrimSpace(authHeader[7:])
		if rawToken != "" && s.database != nil {
			tok, err := s.database.LookupMCPTokenByHash(db.HashMCPToken(rawToken))
			if err == nil && tok != nil {
				var domains []string
				for _, d := range strings.Split(tok.AuthorizedDomains, ",") {
					if t := strings.TrimSpace(d); t != "" {
						domains = append(domains, t)
					}
				}
				return &CallerIdentity{
					UserID:            tok.UserID,
					Role:              tok.Role,
					AuthorizedDomains: domains,
				}, true
			}
		}
		return nil, false
	}

	// 2. Check HMAC headers (from Portal / internal trusted proxy)
	user := r.Header.Get("X-OpenWiki-User")
	role := r.Header.Get("X-OpenWiki-Role")
	domainsStr := r.Header.Get("X-OpenWiki-Domains")
	sig := r.Header.Get("X-OpenWiki-Sig")
	if user != "" || sig != "" {
		secret := "openwiki-hmac-shared-secret"
		if s.cfg != nil && s.cfg.HMACSecret != "" {
			secret = s.cfg.HMACSecret
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(user + ":" + role + ":" + domainsStr))
		expected := hex.EncodeToString(mac.Sum(nil))
		if sig != "" && hmac.Equal([]byte(expected), []byte(sig)) {
			var domains []string
			for _, d := range strings.Split(domainsStr, ",") {
				if t := strings.TrimSpace(d); t != "" {
					domains = append(domains, t)
				}
			}
			return &CallerIdentity{
				UserID:            user,
				Role:              role,
				AuthorizedDomains: domains,
			}, true
		}
		return nil, false
	}

	// 3. Unauthenticated fallback
	if authRequired {
		return nil, false
	}
	return &CallerIdentity{
		UserID: "anonymous",
		Role:   "viewer",
	}, true
}

func (s *Server) mcpAuthRequired() bool {
	return s.cfg != nil && s.cfg.MCPAuthRequired
}

func (s *Server) authorizeProject(ctx context.Context, proj *db.Project) bool {
	caller := CallerFromContext(ctx)
	if caller == nil && !s.mcpAuthRequired() {
		caller = &CallerIdentity{UserID: "anonymous", Role: "viewer"}
	}
	return AuthorizeProjectAccess(caller, proj)
}

