package service

import (
	"errors"
	"fmt"
	"github.com/swimresults/import-service/importer"
	"github.com/swimresults/import-service/model"
	"runtime/debug"
	"strings"
	"sync"
)

func ImportFile(r model.ImportFileRequest, cleanup func()) error {
	printImportInfo(r)

	var run func(model.ImportFileRequest, func())
	switch r.FileExtension {
	case "DSV":
		switch r.FileType {
		case "DEFINITION":
			run = DsvDefinitionImport
		case "RESULT_LIST":
			run = DsvResultListImport
		default:
			return fmt.Errorf("unknown file_type for DSV (%s)", r.FileType)
		}
	case "LEF":
		run = LenexImport
	case "PDF":
		switch r.FileType {
		case "START_LIST":
			run = PdfStartListImport
		case "RESULT_LIST":
			run = PdfResultListImport
		default:
			return fmt.Errorf("unknown file_type for PDF (%s)", r.FileType)
		}
	case "PDF_TXT":
		switch r.FileType {
		case "START_LIST":
			run = PdfTxtStartListImport
		case "RESULT_LIST":
			run = PdfTxtResultListImport
		default:
			return fmt.Errorf("unknown file_type for PDF_TXT (%s)", r.FileType)
		}
	default:
		return fmt.Errorf("unknown file extension (%s)", r.FileExtension)
	}

	key := strings.TrimSpace(r.Meeting)
	if !runningImports.start(key) {
		if r.SessionID != "" {
			SendError(r.SessionID, ErrImportRunning) // stays open, the running import may use the same stream
		}
		return ErrImportRunning
	}
	go func() {
		defer runningImports.finish(key)
		recoverImport(r.SessionID, func() { run(r, cleanup) })
	}()
	return nil
}

// ErrImportRunning is returned if the meeting already has a running import: two at once would mix their data
var ErrImportRunning = errors.New("another import is already running for this meeting")

// importLocks holds the meetings with a running import. Live timing doesn't use it and is never blocked.
type importLocks struct {
	mu      sync.Mutex
	running map[string]bool
}

var (
	runningImports            = &importLocks{running: map[string]bool{}}
	runningCertificateImports = &importLocks{running: map[string]bool{}}
)

func (l *importLocks) start(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running[key] {
		return false
	}
	l.running[key] = true
	return true
}

func (l *importLocks) finish(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.running, key)
}

// shownProblems is how many failed rows the progress stream lists, the rest is only counted
const shownProblems = 10

// finishImport tells the client how the import went and closes its stream. Progress 100 is sent in any case that reached
// the end of the file, the manager app waits for it.
func finishImport(sessionID string, name string, stats *model.ImportFileStats) {
	stats.PrintReport()
	if sessionID == "" {
		return
	}
	for _, row := range stats.UnreadableRows[:min(len(stats.UnreadableRows), shownProblems)] {
		SendLog(sessionID, "Not readable: "+row, "warning")
	}
	if stats.Failed == 0 {
		SendProgress(sessionID, 100, "Import completed")
		SendLog(sessionID, name+" finished successfully", "success")
		SendComplete(sessionID)
		return
	}
	for _, problem := range stats.Problems[:min(len(stats.Problems), shownProblems)] {
		SendLog(sessionID, "Not imported: "+problem, "warning")
	}
	summary := fmt.Sprintf("%s finished, but %d entries could not be imported", name, stats.Failed)
	SendLog(sessionID, summary, "error")
	SendProgress(sessionID, 100, summary)
	CloseSession(sessionID)
}

func DsvDefinitionImport(r model.ImportFileRequest, cleanup func()) {
	defer cleanup()
	fmt.Printf("\t[DSV Definition Import] SessionID: '%s'\n", r.SessionID)
	if r.SessionID != "" {
		SendLog(r.SessionID, "Starting DSV definition import...", "info")
		SendProgress(r.SessionID, 10, "Initializing import")
	} else {
		fmt.Println("\t[DSV Definition Import] WARNING: No SessionID provided, streaming disabled")
	}

	stats, err := importer.ImportDsvDefinitionFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	finishImport(r.SessionID, "DSV definition import", stats)
}

func DsvResultListImport(r model.ImportFileRequest, cleanup func()) {
	defer cleanup()
	fmt.Printf("\t[DSV Result List Import] SessionID: '%s'\n", r.SessionID)
	if r.SessionID != "" {
		SendLog(r.SessionID, "Starting DSV result list import...", "info")
		SendProgress(r.SessionID, 10, "Initializing import")
	} else {
		fmt.Println("\t[DSV Result List Import] WARNING: No SessionID provided, streaming disabled")
	}

	stats, err := importer.ImportDsvResultFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	finishImport(r.SessionID, "DSV result list import", stats)
}

func LenexImport(r model.ImportFileRequest, cleanup func()) {

	fmt.Printf("\t[Lenex Import] with features: '%s'\n", r.Features)

	defer cleanup()
	if r.SessionID != "" {
		SendLog(r.SessionID, "Starting Lenex import...", "info")
		SendProgress(r.SessionID, 5, "Fetching import settings")
	}

	settings, err := GetImportSettingByMeeting(r.Meeting)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	if r.SessionID != "" {
		SendProgress(r.SessionID, 15, "Processing Lenex file")
	}

	// Create progress callback for the importer
	progressCallback := func(progress float64, message string) {
		if r.SessionID != "" {
			SendProgress(r.SessionID, progress, message)
		}
	}

	stats, err := importer.ImportLenexFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents, r.Features, settings, progressCallback)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	finishImport(r.SessionID, "Lenex import", stats)
}

func PdfStartListImport(r model.ImportFileRequest, cleanup func()) {
	defer cleanup()
	if r.SessionID != "" {
		SendLog(r.SessionID, "Starting PDF start list import...", "info")
		SendProgress(r.SessionID, 5, "Fetching import settings")
	}

	settings, err := GetImportSettingByMeeting(r.Meeting)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	if r.SessionID != "" {
		SendProgress(r.SessionID, 15, "Processing PDF file")
	}

	stats, err := importer.ImportPdfStartListFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents, settings.PdfStartListSettings)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	finishImport(r.SessionID, "PDF start list import", stats)
}

func PdfResultListImport(r model.ImportFileRequest, cleanup func()) {
	defer cleanup()
	if r.SessionID != "" {
		SendLog(r.SessionID, "Starting PDF result list import...", "info")
		SendProgress(r.SessionID, 5, "Fetching import settings")
	}

	settings, err := GetImportSettingByMeeting(r.Meeting)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	if r.SessionID != "" {
		SendProgress(r.SessionID, 15, "Processing PDF file")
	}

	stats, err := importer.ImportPdfResultListFile(r.Url, r.Meeting, r.ExcludeEvents, r.IncludeEvents, settings.PdfResultListSettings)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	finishImport(r.SessionID, "PDF result list import", stats)
}

func PdfTxtStartListImport(r model.ImportFileRequest, cleanup func()) {
	defer cleanup()
	if r.SessionID != "" {
		SendLog(r.SessionID, "Starting PDF text start list import...", "info")
		SendProgress(r.SessionID, 5, "Fetching import settings")
	}

	settings, err := GetImportSettingByMeeting(r.Meeting)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	if r.SessionID != "" {
		SendProgress(r.SessionID, 15, "Processing text data")
	}

	stats, err := importer.ImportPdfStartList(r.Text, r.Meeting, r.ExcludeEvents, r.IncludeEvents, settings.PdfStartListSettings)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	finishImport(r.SessionID, "PDF text start list import", stats)
}

func PdfTxtResultListImport(r model.ImportFileRequest, cleanup func()) {
	defer cleanup()
	if r.SessionID != "" {
		SendLog(r.SessionID, "Starting PDF text result list import...", "info")
		SendProgress(r.SessionID, 5, "Fetching import settings")
	}

	settings, err := GetImportSettingByMeeting(r.Meeting)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	if r.SessionID != "" {
		SendProgress(r.SessionID, 15, "Processing text data")
	}

	stats, err := importer.ImportPdfResultList(r.Text, r.Meeting, r.ExcludeEvents, r.IncludeEvents, settings.PdfResultListSettings)
	if err != nil {
		println(err.Error())
		if r.SessionID != "" {
			SendError(r.SessionID, err)
			CloseSession(r.SessionID)
		}
		return
	}

	finishImport(r.SessionID, "PDF text result list import", stats)
}

func printImportInfo(r model.ImportFileRequest) {
	fmt.Println()
	fmt.Println()
	fmt.Printf("\t+----======================================----+\n")
	fmt.Printf("\t|       \033[36mFILE IMPORT GO ROUTINE STARTED!\033[0m        |\n")
	fmt.Printf("\t+----======================================----+\n")
	fmt.Printf("\n")
	fmt.Printf("\t\033[37mFile: \033[36m%s\033[0m\n", r.Url)
	fmt.Printf("\t\033[37mExtension: \033[36m%s\033[0m\n", r.FileExtension)
	fmt.Printf("\t\033[37mType: \033[36m%s\033[0m\n", r.FileType)
	fmt.Printf("\t\033[37mInclude: \033[36m%d\033[0m\n", r.IncludeEvents)
	fmt.Printf("\t\033[37mExclude: \033[36m%d\033[0m\n", r.ExcludeEvents)
	fmt.Println()
	fmt.Println()
}

// recoverImport runs an import and turns a panic (e.g. an unexpected file layout) into an error on the
// progress stream, instead of taking the whole service (and live timing) down
func recoverImport(sessionID string, run func()) {
	defer func() {
		if p := recover(); p != nil {
			err := fmt.Errorf("import failed unexpectedly: %v", p)
			fmt.Printf("%s\n%s\n", err, debug.Stack())
			if sessionID != "" {
				SendError(sessionID, err)
				CloseSession(sessionID)
			}
		}
	}()
	run()
}
