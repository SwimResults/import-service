package service

import (
	"errors"
	"github.com/stretchr/testify/assert"
	"testing"

	"github.com/swimresults/import-service/model"
	"time"
)

func TestGetDurationFromTimeString(t *testing.T) {
	d2, _ := time.ParseDuration("2m34.69s")
	println(d2)
}

func TestEasyWkTimeToDuration_Simple(t *testing.T) {
	ti := 31415

	d, _ := EasyWkTimeToDuration(ti)

	assert.Equal(t, "3m14.15s", d.String())
}

func TestEasyWkTimeToDuration_Zero(t *testing.T) {
	ti := 0
	d, _ := EasyWkTimeToDuration(ti)
	assert.Equal(t, "0s", d.String())
}

func TestEasyWkTimeToDuration_MaxDay(t *testing.T) {
	ti := 595999
	d, _ := EasyWkTimeToDuration(ti)
	assert.Equal(t, "59m59.99s", d.String())
}

func TestEasyWkReactionToDuration_Simple(t *testing.T) {
	ti := 314

	d, _ := EasyWkReactionToDuration(ti)

	assert.Equal(t, "3.14s", d.String())
}

func TestEasyWkReactionToDuration_Zero(t *testing.T) {
	ti := 0
	d, _ := EasyWkReactionToDuration(ti)
	assert.Equal(t, "0s", d.String())
}

func TestEasyWkReactionToDuration_Max(t *testing.T) {
	ti := 999
	d, _ := EasyWkReactionToDuration(ti)
	assert.Equal(t, "9.99s", d.String())
}

func TestAlgeTimeToDuration(t *testing.T) {
	ti := 693060
	d := AlgeTimeToDuration(ti)
	assert.Equal(t, "1m9.306s", d.String())
}

func TestAlgeTimesBelowOneSecond(t *testing.T) {
	for in, want := range map[int]time.Duration{9: 0, 10: time.Millisecond, 4560: 456 * time.Millisecond, 36610000: time.Hour + time.Minute + time.Second} {
		if got := AlgeTimeToDuration(in); got != want {
			t.Errorf("%d: %v, want %v", in, got, want)
		}
	}
	if _, err := AlgeLivetimingRequest("T", model.AlgeActionRequest{Action: "time", Event: 1, Heat: 1, Lane: 1, Meter: 50, Time: -5}); !errors.Is(err, ErrLiveTimingRefused) {
		t.Errorf("negative time: %v", err)
	}
}
