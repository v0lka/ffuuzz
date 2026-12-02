package api

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"
)

// spaHandler serves assets strictly and falls back to the index for client routes.
func (s *Server) spaHandler(c *gin.Context) {
	if s.webFS == nil {
		c.String(http.StatusNotFound, "frontend not built; run: cd web && npm run build")
		return
	}

	// Strip the /ui prefix; Gin's *filepath param includes the leading slash.
	reqPath := c.Param("filepath")
	if reqPath == "" || reqPath == "/" {
		reqPath = "/index.html"
	}
	reqPath = strings.TrimPrefix(reqPath, "/")
	asset := reqPath == "assets" || strings.HasPrefix(reqPath, "assets/")

	// Try to open the requested file.
	f, err := s.webFS.Open(reqPath)
	if err != nil {
		switch {
		case !errors.Is(err, fs.ErrNotExist):
			s.logger.Error().Err(err).Msg("open frontend file failed")
			c.Status(http.StatusInternalServerError)
		case asset:
			c.Status(http.StatusNotFound)
		default:
			s.serveIndex(c)
		}
		return
	}
	defer func() { _ = f.Close() }()

	// Asset directories are not routes; other directories retain SPA fallback.
	stat, err := f.Stat()
	if err != nil {
		s.logger.Error().Err(err).Msg("stat frontend file failed")
		c.Status(http.StatusInternalServerError)
		return
	}
	if stat.IsDir() {
		if asset {
			c.Status(http.StatusNotFound)
		} else {
			s.serveIndex(c)
		}
		return
	}

	// Set cache headers: hashed assets get long cache, index.html gets no-cache.
	if strings.HasPrefix(reqPath, "assets/") {
		c.Header("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		c.Header("Cache-Control", "no-cache")
	}

	// Detect content type from extension.
	ct := contentTypeByExt(reqPath)
	c.Header("Content-Type", ct)
	c.Status(http.StatusOK)

	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(c.Writer, c.Request, stat.Name(), stat.ModTime(), rs)
	} else {
		_, _ = io.Copy(c.Writer, f)
	}
}

func (s *Server) serveIndex(c *gin.Context) {
	if s.webFS == nil {
		c.String(http.StatusNotFound, "frontend not built")
		return
	}

	f, err := s.webFS.Open("index.html")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			c.Status(http.StatusNotFound)
		} else {
			s.logger.Error().Err(err).Msg("open frontend index failed")
			c.Status(http.StatusInternalServerError)
		}
		return
	}
	defer func() { _ = f.Close() }()

	stat, err := f.Stat()
	if err != nil {
		s.logger.Error().Err(err).Msg("stat frontend index failed")
		c.Status(http.StatusInternalServerError)
		return
	}
	if stat.IsDir() {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Cache-Control", "no-cache")
	c.Status(http.StatusOK)

	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(c.Writer, c.Request, "index.html", stat.ModTime(), rs)
	} else {
		_, _ = io.Copy(c.Writer, f)
	}
}

func contentTypeByExt(name string) string {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript"
	case ".css":
		return "text/css"
	case ".json":
		return "application/json"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".ttf":
		return "font/ttf"
	case ".map":
		return "application/json"
	default:
		return "application/octet-stream"
	}
}
