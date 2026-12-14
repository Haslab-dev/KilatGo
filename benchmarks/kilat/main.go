package main

import (
	"net/http"
	"os"

	"github.com/Haslab-dev/kilatgo"
)

type jsonMsg struct {
	Message string `json:"message"`
}

func main() {
	app := kilatgo.New()

	app.GET("/", func(c *kilatgo.Ctx) error {
		return c.Text(http.StatusOK, "Hi")
	})

	app.GET("/json", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, jsonMsg{Message: "Hello, World!"})
	})

	app.GET("/id/:id", func(c *kilatgo.Ctx) error {
		return c.Text(http.StatusOK, c.Param("id")+" "+c.Query("name"))
	})

	app.POST("/json", func(c *kilatgo.Ctx) error {
		var body map[string]any
		if err := c.BindJSON(&body); err != nil {
			return err
		}
		return c.JSON(http.StatusOK, body)
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "4001"
	}
	_ = app.ListenQuiet(":" + port)
}
