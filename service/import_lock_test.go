package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/swimresults/import-service/model"
)

func drain(t *testing.T, s *StreamSession) string {
	t.Helper()
	timeout := make(chan struct{})
	timer := time.AfterFunc(5*time.Second, func() { close(timeout) })
	defer timer.Stop()
	var all []string
	for {
		msg, ok := s.Next(timeout)
		if !ok {
			select {
			case <-timeout:
				t.Fatal("the stream was not closed")
			default:
			}
			return strings.Join(all, "\n")
		}
		all = append(all, msg)
	}
}

func TestOneImportPerMeeting(t *testing.T) {
	require.True(t, runningImports.start("LOCK"))
	session := CreateSession("lock-test")
	request := model.ImportFileRequest{Meeting: " LOCK ", FileExtension: "DSV", FileType: "RESULT_LIST", Url: "/missing", SessionID: "lock-test"}

	require.ErrorIs(t, ImportFile(request, func() {}), ErrImportRunning)
	_, open := GetSession("lock-test")
	assert.True(t, open, "the running import may use the same stream")

	runningImports.finish("LOCK")
	require.NoError(t, ImportFile(request, func() {}))
	messages := drain(t, session) // ends, although the import failed
	assert.Contains(t, messages, `"level":"error"`)
	assert.NotContains(t, messages, "finished")

	require.Eventually(t, func() bool { // the failed import doesn't block the next one
		if !runningImports.start("LOCK") {
			return false
		}
		runningImports.finish("LOCK")
		return true
	}, 5*time.Second, 5*time.Millisecond)

	require.Error(t, ImportFile(model.ImportFileRequest{Meeting: "LOCK", FileExtension: "XYZ"}, func() {}))
	require.True(t, runningImports.start("LOCK"), "an unknown file type doesn't block")
	runningImports.finish("LOCK")
}

func TestFinishImportReportsProblems(t *testing.T) {
	session := CreateSession("finish-ok")
	finishImport("finish-ok", "Lenex import", &model.ImportFileStats{})
	assert.Contains(t, drain(t, session), "Lenex import finished successfully")

	stats := &model.ImportFileStats{}
	for i := range 50 {
		stats.Fail(fmt.Sprintf("row %d", i), errors.New("broken"))
	}
	session = CreateSession("finish-failed")
	finishImport("finish-failed", "Lenex import", stats)
	messages := drain(t, session)
	assert.Contains(t, messages, "50 entries could not be imported")
	assert.Contains(t, messages, `"progress":100`)
	assert.Equal(t, 10, strings.Count(messages, "Not imported:"))
	assert.NotContains(t, messages, "successfully")
}
