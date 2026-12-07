// Package apidocs embeds the API contract in the executable.
package apidocs

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

//go:embed openapi.json
var specification []byte

//go:embed index.html
var index []byte

type Features struct{ Notes, Files, Sessions, Metrics bool }

// Document returns a fresh document describing the routes enabled for this app.
// Its returned bytes are detached from embedded data and safe to hand to callers.
func Document(features Features) []byte {
	var doc map[string]interface{}
	if err := json.Unmarshal(specification, &doc); err != nil {
		panic("invalid embedded OpenAPI specification")
	}
	paths := doc["paths"].(map[string]interface{})
	for path := range paths {
		if (!features.Notes && strings.HasPrefix(path, "/api/notes")) ||
			(!features.Files && strings.HasPrefix(path, "/api/files")) ||
			(!features.Sessions && (path == "/api/auth/refresh" || path == "/api/auth/logout")) ||
			(!features.Metrics && path == "/metrics") {
			delete(paths, path)
		}
	}
	if !features.Sessions {
		login := paths["/api/auth/login"].(map[string]interface{})["post"].(map[string]interface{})
		delete(login["responses"].(map[string]interface{}), "503")
		login["responses"].(map[string]interface{})["200"] = map[string]interface{}{
			"description": "登录成功；data 是 JWT 字符串。JWT 模式没有刷新或退出接口。",
			"content":     map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{"$ref": "#/components/schemas/JWTResponse"}}},
		}
	}
	for _, item := range paths {
		for _, value := range item.(map[string]interface{}) {
			op, ok := value.(map[string]interface{})
			if !ok || op["responses"] == nil {
				continue
			}
			if !features.Sessions {
				// Session middleware is the optional dependency that returns 503.
				if op["security"] != nil {
					delete(op["responses"].(map[string]interface{}), "503")
				}
			}
		}
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		panic("cannot encode OpenAPI specification")
	}
	return out
}

func Register(engine *gin.Engine, features Features) {
	document := Document(features)
	engine.GET("/docs", func(c *gin.Context) { c.Redirect(http.StatusTemporaryRedirect, "/docs/") })
	engine.GET("/docs/", func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, "text/html; charset=utf-8", index)
	})
	engine.GET("/openapi.json", func(c *gin.Context) { c.Data(http.StatusOK, "application/json; charset=utf-8", document) })
}
