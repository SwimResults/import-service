package service

import (
	"errors"
	"fmt"
	"runtime/debug"
	"strings"

	"github.com/swimresults/import-service/importer"
	"github.com/swimresults/import-service/model"
)

// ErrPreviewFile: the file (or the settings for it) can't be used
var ErrPreviewFile = errors.New("the file can't be imported")

// PreviewFile returns what importing the file would change, without changing anything
func PreviewFile(r model.ImportFileRequest) (preview *model.ImportPreview, err error) {
	if runningImports.isRunning(strings.TrimSpace(r.Meeting)) {
		return nil, ErrImportRunning // the data is changing right now
	}
	fmt.Printf("preview of an import (%s, %s) for meeting '%s': nothing is written, whatever the importers print\n", r.FileExtension, r.FileType, r.Meeting)
	defer func() {
		if p := recover(); p != nil {
			fmt.Printf("preview failed unexpectedly: %v\n%s\n", p, debug.Stack())
			preview, err = nil, fmt.Errorf("%w: %v", ErrPreviewFile, p)
		}
	}()

	var settings model.ImportSetting
	if r.FileExtension != "DSV" {
		if settings, err = GetImportSettingByMeeting(r.Meeting); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrPreviewFile, err)
		}
	}
	preview, err = importer.Preview(r, settings)
	if err != nil && !errors.Is(err, importer.ErrPreviewData) {
		err = fmt.Errorf("%w: %w", ErrPreviewFile, err)
	}
	return preview, err
}

func (l *importLocks) isRunning(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running[key]
}
