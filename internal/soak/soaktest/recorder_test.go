package soaktest_test

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

func TestRecorder(t *testing.T) {
	var r soaktest.Recorder[int]
	assert.Empty(t, r.All())
	record := r.Record // as a lane passes it, a func(T)
	record(3)
	record(1)
	got := r.All()
	assert.Equal(t, []int{3, 1}, got, "in order")
	got[0] = 9
	record(2)
	assert.Equal(t, []int{3, 1, 2}, r.All(), "All is a copy")
}

func TestRecorderConcurrent(t *testing.T) {
	var (
		r  soaktest.Recorder[int]
		wg sync.WaitGroup
	)
	for i := range 8 {
		wg.Go(func() {
			for range 100 {
				r.Record(i)
				_ = r.All()
			}
		})
	}
	wg.Wait()
	assert.Len(t, r.All(), 800)
}
