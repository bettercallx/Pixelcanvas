// HTTP side of the admin login
// POST /api/login   {"username":"admin","password":"..."} -> 200 + session cookie / 401 / 429 / 403 when admin is not configured
// POST /api/logout  clears the cookie
// GET  /api/me      {"configured":bool,"admin":bool}: lets the page decide what to show
// requireAdmin guards the routes only the admin may use (rollback and its history)
package main

import (
	"errors"
	"net"
	"net/http"

	"github.com/gin-gonic/gin"
)

const errAdminDisabled = "admin login is not configured: set ADMIN_PASSWORD_HASH and SESSION_SECRET (go run ./cmd/hashpw)"

// isAdmin reports whether the request carries a valid admin session cookie.
func (s *Server) isAdmin(c *gin.Context) bool {
	if s.auth == nil {
		return false
	}
	token, err := c.Cookie(adminCookie)
	return err == nil && s.auth.Verify(token)
}

// requireAdmin answers 403 when admin features are off and 401 when the caller isn't logged in.
func (s *Server) requireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.auth == nil {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": errAdminDisabled})
			return
		}
		if !s.isAdmin(c) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "admin login required"})
			return
		}
		c.Next()
	}
}

func (s *Server) login(c *gin.Context) {
	if s.auth == nil {
		c.JSON(http.StatusForbidden, gin.H{"error": errAdminDisabled})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "body must be {\"username\":...,\"password\":...}"})
		return
	}

	token, err := s.auth.Login(req.Username, req.Password, clientAddr(c))
	switch {
	case errors.Is(err, ErrTooManyAttempts):
		c.Header("Retry-After", "60")
		c.JSON(http.StatusTooManyRequests, gin.H{"error": err.Error()})
	case errors.Is(err, ErrBadCredentials):
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
	case err != nil:
		internalError(c, err)
	default:
		setAdminCookie(c, token, int(sessionTTL.Seconds()))
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"admin": true})
	}
}

func (s *Server) logout(c *gin.Context) {
	setAdminCookie(c, "", -1)
	c.JSON(http.StatusOK, gin.H{"admin": false})
}

func (s *Server) me(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"configured": s.auth != nil, "admin": s.isAdmin(c)})
}

// HttpOnly keeps scripts from reading the token, SameSite=Strict keeps other sites from making the
// browser send it. Secure is added whenever the request came in over HTTPS.
func setAdminCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     adminCookie,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteStrictMode,
	})
}

// clientAddr is the caller's address for the login limit. Nginx overwrites X-Real-IP with the real
// remote address (nginx.conf), so behind it the header can be trusted; the servers aren't reachable
// any other way when deployed with compose.
func clientAddr(c *gin.Context) string {
	if ip := c.GetHeader("X-Real-IP"); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err != nil {
		return c.Request.RemoteAddr
	}
	return host
}
