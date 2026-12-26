package controller

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/swimresults/service-core/security"
)

var errAccessDenied = errors.New("insufficient permissions for this meeting")

// requireMeetingAccess is for routes that only know the meeting after reading the request. Service requests, admins and
// managers of the meeting pass; everybody else gets a 403 and false.
func requireMeetingAccess(c *gin.Context, meeting string) bool {
	claims := security.GetKeycloakClaims(c)
	if security.IsServiceRequest(c) || security.IsAdmin(claims) || security.CanAccessMeeting(claims, meeting) {
		return true
	}
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": errAccessDenied.Error()})
	return false
}
