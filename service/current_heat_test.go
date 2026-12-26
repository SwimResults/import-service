package service

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/swimresults/import-service/model"
)

func TestCurrentHeatAfterRestart(t *testing.T) {
	old := lastStartedHeat
	t.Cleanup(func() { lastStartedHeat = old })
	reads := 0
	answer := func(event, heat int, at time.Time, err error) {
		lastStartedHeat = func(string) (int, int, time.Time, error) { reads++; return event, heat, at, err }
	}
	current := func(meeting string) [2]int { e, h := getCurrentHeatEvent(meeting); return [2]int{e, h} }

	answer(0, 0, time.Time{}, errors.New("not reachable"))
	assert.Equal(t, [2]int{0, 0}, current("HEAT1"))
	answer(5, 2, time.Now().Add(-24*time.Hour), nil)
	assert.Equal(t, [2]int{0, 0}, current("HEAT1"), "heat of the day before")
	answer(5, 2, time.Now().Add(-2*time.Minute), nil)
	assert.Equal(t, [2]int{5, 2}, current("HEAT1"))

	reads = 0
	assert.Equal(t, [2]int{5, 2}, current("HEAT1"))
	setCurrentHeatEvent("HEAT1", 5, 3)
	assert.Equal(t, [2]int{5, 3}, current("HEAT1"))
	setCurrentHeatEvent("HEAT2", 1, 1)
	assert.Equal(t, [2]int{1, 1}, current("HEAT2"))
	assert.Zero(t, reads, "only asked once after a restart")
}

func TestFinishWithoutHeat(t *testing.T) {
	old := lastStartedHeat
	t.Cleanup(func() { lastStartedHeat = old })
	lastStartedHeat = func(string) (int, int, time.Time, error) { return 0, 0, time.Time{}, nil }
	fakeLiveData(t)

	answer, err := AlgeLivetimingRequest("HEAT3", model.AlgeActionRequest{Action: "STOP"})
	assert.Equal(t, "OK", answer)
	assert.NoError(t, err)
}
