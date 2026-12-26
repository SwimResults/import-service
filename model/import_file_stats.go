package model

import (
	"errors"
	"fmt"
	"net/url"
	"sync"
)

const (
	// maxProblems limits the texts that are kept, all problems are counted
	maxProblems = 20
	// maxUnreachable requests without any answer end an import: a service is down, and the rest would be lost as well
	maxUnreachable = 5
)

type ImportFileStats struct {
	Found    ImportFileStatsEntries `json:"found"`
	Created  ImportFileStatsEntries `json:"created"`
	Imported ImportFileStatsEntries `json:"imported"`

	Failed   int      `json:"failed"`   // rows that could not be imported
	Problems []string `json:"problems"` // description of the first ones

	Unreadable     int      `json:"unreadable"`      // rows of a PDF that could not be read
	UnreadableRows []string `json:"unreadable_rows"` // description of the first ones

	mu          sync.Mutex // Lenex athletes are imported in parallel
	unreachable int
	lastError   error
}

// Count changes the numbers after a successful request
func (stats *ImportFileStats) Count(change func()) {
	stats.mu.Lock()
	defer stats.mu.Unlock()
	change()
}

// Fail notes a row that could not be imported; the import goes on with the next one
func (stats *ImportFileStats) Fail(what string, err error) {
	stats.mu.Lock()
	defer stats.mu.Unlock()
	stats.Failed++
	if len(stats.Problems) < maxProblems {
		stats.Problems = append(stats.Problems, fmt.Sprintf("%s: %v", what, err))
	}
	var noAnswer *url.Error
	if errors.As(err, &noAnswer) {
		stats.unreachable++
		stats.lastError = err
	}
}

// CouldNotRead notes a row of the file that isn't in the expected format
func (stats *ImportFileStats) CouldNotRead(what string, err error) {
	stats.mu.Lock()
	defer stats.mu.Unlock()
	stats.Unreadable++
	if len(stats.UnreadableRows) < maxProblems {
		stats.UnreadableRows = append(stats.UnreadableRows, fmt.Sprintf("%s: %v", what, err))
	}
}

// Unreachable returns an error if too many requests weren't answered at all, so going on makes no sense
func (stats *ImportFileStats) Unreachable() error {
	stats.mu.Lock()
	defer stats.mu.Unlock()
	if stats.unreachable < maxUnreachable {
		return nil
	}
	return fmt.Errorf("import stopped, a service is not reachable: %w", stats.lastError)
}

type ImportFileStatsEntries struct {
	Events            int `json:"events"`
	AgeGroups         int `json:"age_groups"`
	Athletes          int `json:"athletes"`
	Teams             int `json:"teams"`
	Heats             int `json:"heats"`
	Starts            int `json:"starts"`
	Results           int `json:"results"`
	Disqualifications int `json:"disqualifications"`
}

func (stats *ImportFileStats) PrintReport() {
	if stats == nil {
		println("trying to print nil ImportFileStats")
		return
	}
	fmt.Printf("\n\n--===[ IMPORT REPORT ]===--\n")
	fmt.Printf("  -> events: (%d, %d, %d)\n", stats.Found.Events, stats.Created.Events, stats.Imported.Events)
	fmt.Printf("  -> age_groups: (%d, %d, %d)\n", stats.Found.AgeGroups, stats.Created.AgeGroups, stats.Imported.AgeGroups)
	fmt.Printf("  -> teams: (%d, %d, %d)\n", stats.Found.Teams, stats.Created.Teams, stats.Imported.Teams)
	fmt.Printf("  -> athletes: (%d, %d, %d)\n", stats.Found.Athletes, stats.Created.Athletes, stats.Imported.Athletes)
	fmt.Printf("  -> heats: (%d, %d, %d)\n", stats.Found.Heats, stats.Created.Heats, stats.Imported.Heats)
	fmt.Printf("  -> starts: (%d, %d, %d)\n", stats.Found.Starts, stats.Created.Starts, stats.Imported.Starts)
	fmt.Printf("  -> results: (%d, %d, %d)\n", stats.Found.Results, stats.Created.Results, stats.Imported.Results)
	fmt.Printf("  -> disqualifications: (%d, %d, %d)\n", stats.Found.Disqualifications, stats.Created.Disqualifications, stats.Imported.Disqualifications)
	fmt.Printf("  -> failed: %d\n", stats.Failed)
	fmt.Printf("\n---------------------------\n\n")
}

type ImportCertificateStats struct {
	Amount int `json:"amount"` // imported certificates
	Failed int `json:"failed"` // files that could not be imported
}
