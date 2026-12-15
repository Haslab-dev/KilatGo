package kilatgo

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// ProblemDetail implements RFC 7807 / RFC 9457 Problem Details for HTTP APIs.
type ProblemDetail struct {
	Type     string         `json:"type"`
	Title    string         `json:"title"`
	Status   int            `json:"status"`
	Detail   string         `json:"detail,omitempty"`
	Instance string         `json:"instance,omitempty"`
	Extra    map[string]any `json:"extensions,omitempty"`
}

func (p *ProblemDetail) Error() string {
	if p.Detail != "" {
		return p.Detail
	}
	return p.Title
}

// NewProblem creates an RFC 7807 ProblemDetail error.
func NewProblem(status int, title, detail string) *ProblemDetail {
	if title == "" {
		title = http.StatusText(status)
	}
	return &ProblemDetail{
		Type:   fmt.Sprintf("https://httpstatuses.com/%d", status),
		Title:  title,
		Status: status,
		Detail: detail,
	}
}

// Problem writes an RFC 7807 application/problem+json response.
func (c *Ctx) Problem(p *ProblemDetail) error {
	if p.Status == 0 {
		p.Status = http.StatusInternalServerError
	}
	if p.Instance == "" {
		p.Instance = c.Path()
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if c.fastMode {
		return c.fastWriteResponse(p.Status, "application/problem+json", b)
	}
	c.statusCode = p.Status
	c.Writer.Header().Set("Content-Type", "application/problem+json")
	c.Writer.WriteHeader(p.Status)
	_, err = c.Writer.Write(b)
	return err
}

// Swagger registers /openapi.json and /docs (Swagger UI) reflecting all registered routes.
func (a *App) Swagger(title, version string) *App {
	if title == "" {
		title = a.config.AppName
	}
	if version == "" {
		version = "1.0.0"
	}

	a.GET("/openapi.json", func(c *Ctx) error {
		paths := make(map[string]map[string]any)
		for _, r := range a.routes {
			if r.Path == "/openapi.json" || r.Path == "/docs" {
				continue
			}
			// Convert :param to {param} for OpenAPI 3.0
			oaPath := r.Path
			var params []map[string]any
			for _, seg := range strings.Split(r.Path, "/") {
				if strings.HasPrefix(seg, ":") && len(seg) > 1 {
					name := seg[1:]
					oaPath = strings.Replace(oaPath, seg, "{"+name+"}", 1)
					params = append(params, map[string]any{
						"name":     name,
						"in":       "path",
						"required": true,
						"schema":   map[string]string{"type": "string"},
					})
				}
			}
			if paths[oaPath] == nil {
				paths[oaPath] = make(map[string]any)
			}
			op := map[string]any{
				"responses": map[string]any{
					"200": map[string]any{"description": "OK"},
				},
			}
			if len(params) > 0 {
				op["parameters"] = params
			}
			paths[oaPath][strings.ToLower(r.Method)] = op
		}
		return c.JSON(http.StatusOK, map[string]any{
			"openapi": "3.0.3",
			"info":    map[string]string{"title": title, "version": version},
			"paths":   paths,
		})
	})

	a.GET("/docs", func(c *Ctx) error {
		html := fmt.Sprintf(`<!DOCTYPE html>
<html><head><title>%s - API Docs</title>
<link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5/swagger-ui.css">
</head><body><div id="swagger-ui"></div>
<script src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
<script>SwaggerUIBundle({url:'/openapi.json',dom_id:'#swagger-ui'});</script>
</body></html>`, title)
		return c.HTML(http.StatusOK, html)
	})

	return a
}
