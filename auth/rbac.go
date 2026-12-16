package auth

import (
	"net/http"
	"strings"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

func extractClaims(c *kilatgo.Ctx) (map[string]any, bool) {
	for _, key := range []string{"user", "claims"} {
		if v := c.Locals(key); v != nil {
			if m, ok := v.(map[string]any); ok {
				return m, true
			}
		}
	}
	return nil, false
}

func collectStringSet(val any) map[string]bool {
	set := make(map[string]bool)
	switch v := val.(type) {
	case string:
		for _, part := range strings.Fields(v) {
			set[part] = true
		}
	case []string:
		for _, s := range v {
			set[s] = true
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				set[s] = true
			}
		}
	}
	return set
}

// RequireRole returns a middleware that allows the request if the authenticated
// claims in c.Locals("user") contain at least one of the required roles.
func RequireRole(roles ...string) kilatgo.Middleware {
	return func(c *kilatgo.Ctx) error {
		claims, ok := extractClaims(c)
		if !ok {
			return c.Problem(kilatgo.NewProblem(http.StatusUnauthorized, "Unauthorized", "Missing authentication claims"))
		}
		if len(roles) == 0 {
			return c.Next()
		}
		userRoles := make(map[string]bool)
		for _, k := range []string{"role", "roles"} {
			for r := range collectStringSet(claims[k]) {
				userRoles[r] = true
			}
		}
		for _, req := range roles {
			if userRoles[req] {
				return c.Next()
			}
		}
		return c.Problem(kilatgo.NewProblem(http.StatusForbidden, "Forbidden", "Insufficient role"))
	}
}

// RequirePermission returns a middleware that allows the request only if the
// authenticated claims in c.Locals("user") contain all required permissions.
func RequirePermission(perms ...string) kilatgo.Middleware {
	return func(c *kilatgo.Ctx) error {
		claims, ok := extractClaims(c)
		if !ok {
			return c.Problem(kilatgo.NewProblem(http.StatusUnauthorized, "Unauthorized", "Missing authentication claims"))
		}
		if len(perms) == 0 {
			return c.Next()
		}
		userPerms := make(map[string]bool)
		for _, k := range []string{"permissions", "perms", "scope"} {
			for p := range collectStringSet(claims[k]) {
				userPerms[p] = true
			}
		}
		for _, req := range perms {
			if !userPerms[req] {
				return c.Problem(kilatgo.NewProblem(http.StatusForbidden, "Forbidden", "Missing required permission: "+req))
			}
		}
		return c.Next()
	}
}
