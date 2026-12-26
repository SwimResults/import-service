package controller

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/swimresults/import-service/importer"
	"github.com/swimresults/import-service/service"
)

func TestLiveTimingStatus(t *testing.T) {
	assert.Equal(t, 422, liveTimingStatus(fmt.Errorf("%w: empty lane", service.ErrLiveTimingRefused)))
	assert.Equal(t, 500, liveTimingStatus(&importer.StatusError{Request: "import result", Status: 500}))
	assert.Equal(t, 503, liveTimingStatus(errors.New("connection refused")))
}
