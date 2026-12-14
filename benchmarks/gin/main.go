package main

import (
	"net/http"
	"os"

	"github.com/gin-gonic/gin"
)

type jsonMsg struct {
	Message string `json:"message"`
}

func main() {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()

	r.GET("/", func(c *gin.Context) {
		c.String(http.StatusOK, "Hi")
	})

	r.GET("/json", func(c *gin.Context) {
		c.JSON(http.StatusOK, jsonMsg{Message: "Hello, World!"})
	})

	r.GET("/id/:id", func(c *gin.Context) {
		c.String(http.StatusOK, c.Param("id")+" "+c.Query("name"))
	})

	r.POST("/json", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, body)
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "4003"
	}
	_ = r.Run(":" + port)
}
