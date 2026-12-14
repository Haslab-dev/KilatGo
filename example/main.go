package main

import (
	"log"
	"net/http"

	"github.com/Haslab-dev/kilatgo"
	"github.com/Haslab-dev/kilatgo/middleware"
)

func main() {
	app := kilatgo.New()
	app.Use(middleware.Logger(), middleware.CORS())

	app.GET("/", func(c *kilatgo.Ctx) error {
		return c.HTML(http.StatusOK, `<!doctype html>
<html>
  <head><title>KilatGo</title></head>
  <body>
    <h1>⚡ KilatGo</h1>
    <p>HTML-first &amp; high-speed web framework for Go, inspired by KilatJS.</p>
  </body>
</html>`)
	})

	app.GET("/api/health", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
	})

	app.GET("/users/:id", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, map[string]string{
			"id":   c.Param("id"),
			"name": c.Query("name"),
		})
	})

	log.Fatal(app.Listen(":3000"))
}
