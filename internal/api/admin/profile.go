package admin

import (
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

// Profile is the signed-in user's own record, without secrets.
type Profile struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	Role        string `json:"role"`
	Status      string `json:"status"`
	QuotaMicros int64  `json:"quota_micros"`
	UsedMicros  int64  `json:"used_micros"`
	RPMLimit    int    `json:"rpm_limit"`
	CreatedAt   any    `json:"created_at"`
}

// handleProfile returns the caller's own account.
func (s *Server) handleProfile(c *gin.Context) {
	sess := CurrentSession(c)
	u, err := s.Store.GetUser(c.Request.Context(), sess.UserID)
	if err != nil {
		writeErr(c, err)
		return
	}
	writeJSON(c, http.StatusOK, Profile{
		ID: u.ID, Email: u.Email, Role: u.Role, Status: u.Status,
		QuotaMicros: u.QuotaMicros, UsedMicros: u.UsedMicros,
		RPMLimit: u.RPMLimit, CreatedAt: u.CreatedAt,
	})
}

// handleChangePassword rotates the caller's password. The current password is
// required so a stolen session cannot lock the owner out.
func (s *Server) handleChangePassword(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		Current string `json:"current_password"`
		Next    string `json:"new_password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)).Decode(&body); err != nil {
		writeJSON(c, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	if len(body.Next) < 8 {
		writeJSON(c, http.StatusBadRequest, map[string]string{"error": "新密码至少 8 位"})
		return
	}
	u, err := s.Store.GetUser(c.Request.Context(), sess.UserID)
	if err != nil {
		writeErr(c, err)
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(body.Current)) != nil {
		writeJSON(c, http.StatusForbidden, map[string]string{"error": "当前密码不正确"})
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(body.Next), bcrypt.DefaultCost)
	if err != nil {
		writeJSON(c, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := s.Store.SetUserPassword(c.Request.Context(), u.ID, string(hash)); err != nil {
		writeErr(c, err)
		return
	}
	s.audit(c, sess, "profile.password", u.ID, nil)
	writeJSON(c, http.StatusOK, map[string]string{"ok": "true"})
}
