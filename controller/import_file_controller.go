package controller

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/swimresults/import-service/dto"
	"github.com/swimresults/import-service/importer"
	"github.com/swimresults/import-service/model"
	"github.com/swimresults/import-service/service"
	"github.com/swimresults/service-core/security"
)

func importFileController() {
	security.Route(router, http.MethodPost, "/file", security.PermissionManager, importFile)
	security.Route(router, http.MethodPost, "/file/preview", security.PermissionManager, previewFile)
	security.Route(router, http.MethodGet, "/stream/:sessionId", security.PermissionManager, streamProgress)
	security.Route(router, http.MethodPost, "/pdf_to_text", security.PermissionManager, readPdfToText)
	security.Route(router, http.MethodPost, "/certificates", security.PermissionManager, importCertificates)
}

func importFile(c *gin.Context) {
	request, cleanup, err := parseImportFileRequest(c)
	if errors.Is(err, errAccessDenied) {
		return // already answered
	}
	if err != nil {
		c.IndentedJSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}

	if !requireMeetingAccess(c, request.Meeting) {
		cleanup()
		return
	}

	err = service.ImportFile(request, cleanup)
	if err != nil {
		cleanup()
		c.IndentedJSON(importErrorStatus(err), gin.H{"message": err.Error()})
		return
	}

	c.Status(http.StatusOK)
}

// previewFile takes the same request as importFile, but only answers what the import would change
func previewFile(c *gin.Context) {
	request, cleanup, err := parseImportFileRequest(c)
	if errors.Is(err, errAccessDenied) {
		return // already answered
	}
	if err != nil {
		c.IndentedJSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	defer cleanup()
	if strings.HasPrefix(c.ContentType(), "multipart/") {
		defer os.Remove(request.Url) // the upload; the import sends the file again
	}

	if !requireMeetingAccess(c, request.Meeting) {
		return
	}

	preview, err := service.PreviewFile(request)
	switch {
	case err == nil:
		c.JSON(http.StatusOK, preview)
	case errors.Is(err, service.ErrImportRunning):
		c.IndentedJSON(http.StatusConflict, gin.H{"message": err.Error()})
	case errors.Is(err, service.ErrPreviewFile):
		c.IndentedJSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
	default:
		c.IndentedJSON(http.StatusServiceUnavailable, gin.H{"message": err.Error()})
	}
}

// parseImportFileRequest supports both JSON (existing clients) and multipart uploads (new clients).
// For multipart, the file is saved to assets/files/{meeting}/import and the request URL is set to the stored path.
// The caller receives a cleanup function for compatibility with the JSON flow.
func parseImportFileRequest(c *gin.Context) (model.ImportFileRequest, func(), error) {
	cleanup := func() {}
	contentType := c.ContentType()

	// Multipart file upload path
	if strings.HasPrefix(contentType, "multipart/") {
		var req model.ImportFileRequest
		if err := c.ShouldBind(&req); err != nil {
			return req, cleanup, err
		}

		fileHeader, err := c.FormFile("file")
		if err != nil {
			return req, cleanup, err
		}

		src, err := fileHeader.Open()
		if err != nil {
			return req, cleanup, err
		}
		defer src.Close()

		meetingID := strings.TrimSpace(req.Meeting)
		if meetingID == "" {
			return req, cleanup, fmt.Errorf("meeting is required for multipart upload")
		}
		if strings.Contains(meetingID, "/") || strings.Contains(meetingID, "\\") || meetingID == "." || meetingID == ".." {
			return req, cleanup, fmt.Errorf("invalid meeting id")
		}

		if !requireMeetingAccess(c, meetingID) { // before anything is stored
			return req, cleanup, errAccessDenied
		}

		uploadDir := filepath.Join("assets", "files", meetingID, "import")
		if err = os.MkdirAll(uploadDir, 0o755); err != nil {
			return req, cleanup, err
		}

		storedFile, err := os.CreateTemp(uploadDir, "import-*"+filepath.Ext(fileHeader.Filename))
		if err != nil {
			return req, cleanup, err
		}

		if _, err = io.Copy(storedFile, src); err != nil {
			storedFile.Close()
			os.Remove(storedFile.Name())
			return req, cleanup, err
		}

		if err = storedFile.Close(); err != nil {
			os.Remove(storedFile.Name())
			return req, cleanup, err
		}

		req.Url = storedFile.Name()

		// Infer extension from uploaded filename if not provided
		if req.FileExtension == "" {
			ext := strings.TrimPrefix(strings.ToUpper(filepath.Ext(fileHeader.Filename)), ".")
			req.FileExtension = ext
		}

		return req, cleanup, nil
	}

	// JSON path (existing behavior)
	var req model.ImportFileRequest
	if err := c.BindJSON(&req); err != nil {
		return req, cleanup, err
	}
	if req.FileExtension != "PDF_TXT" { // its text is part of the request
		if err := importer.CheckRemoteSource(req.Url); err != nil {
			return req, cleanup, err
		}
	}
	return req, cleanup, nil
}

func readPdfToText(c *gin.Context) {
	var request model.ImportFileRequest
	if err := c.BindJSON(&request); err != nil {
		c.IndentedJSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}

	if err := importer.CheckRemoteSource(request.Url); err != nil {
		c.IndentedJSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}

	text, err := importer.GetPdfFileContent(request.Url)
	if err != nil {
		c.IndentedJSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}

	request.Text = text
	c.IndentedJSON(http.StatusOK, request)
}

func importCertificates(c *gin.Context) {
	var request dto.ImportCertificatesRequestDto
	if err := c.BindJSON(&request); err != nil {
		c.IndentedJSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}

	if !requireMeetingAccess(c, request.Meeting) {
		return
	}
	if !filepath.IsLocal(strings.TrimLeft(request.Directory, "/")) {
		c.IndentedJSON(http.StatusBadRequest, gin.H{"message": "invalid directory"})
		return
	}

	err := service.ImportCertificates(request)
	if err != nil {
		c.IndentedJSON(importErrorStatus(err), gin.H{"message": err.Error()})
		return
	}

	c.Status(http.StatusOK)
}

func importErrorStatus(err error) int {
	if errors.Is(err, service.ErrImportRunning) {
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// streamProgress establishes an SSE connection for real-time progress updates
func streamProgress(c *gin.Context) {
	sessionID := c.Param("sessionId")

	// Create a new session
	session := service.CreateSession(sessionID)
	defer session.Close()

	// Set headers for SSE
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Access-Control-Allow-Origin", "*")

	// Send initial connection success message
	service.SendLog(sessionID, "Connected to import stream", "info")

	// Stream events to client until the import or the client ends
	c.Stream(func(w io.Writer) bool {
		msg, ok := session.Next(c.Request.Context().Done())
		if ok {
			c.SSEvent("message", msg)
		}
		return ok
	})
}
