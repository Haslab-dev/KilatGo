package main

import (
	"os"

	"github.com/gofiber/fiber/v2"
)

type jsonMsg struct {
	Message string `json:"message"`
}

func main() {
	app := fiber.New(fiber.Config{
		DisableStartupMessage: true,
	})

	app.Get("/", func(c *fiber.Ctx) error {
		return c.SendString("Hi")
	})

	app.Get("/json", func(c *fiber.Ctx) error {
		return c.JSON(jsonMsg{Message: "Hello, World!"})
	})

	app.Get("/id/:id", func(c *fiber.Ctx) error {
		return c.SendString(c.Params("id") + " " + c.Query("name"))
	})

	app.Post("/json", func(c *fiber.Ctx) error {
		var body map[string]any
		if err := c.BodyParser(&body); err != nil {
			return err
		}
		return c.JSON(body)
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "4002"
	}
	_ = app.Listen(":" + port)
}
