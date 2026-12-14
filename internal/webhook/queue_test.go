package webhook

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func items(q *queue) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]string, len(q.items))
	for i, b := range q.items {
		out[i] = string(b)
	}
	return out
}

func pushN(t *testing.T, q *queue, from, to int) int {
	t.Helper()
	dropped := 0
	for i := from; i <= to; i++ {
		n, ok, _ := q.push([]byte(strconv.Itoa(i)))
		require.True(t, ok)
		dropped += n
	}
	return dropped
}

func TestQueue(t *testing.T) {
	t.Run("overflow drops the oldest not in flight", func(t *testing.T) {
		q := newQueue(3)
		gen := q.bump()
		assert.Zero(t, pushN(t, q, 1, 3))
		batch, ok := q.pin(1, gen)
		require.True(t, ok)
		assert.Equal(t, [][]byte{[]byte("1")}, batch)
		assert.Equal(t, 2, pushN(t, q, 4, 5)) // drops 2, then 3; 1 is in flight
		assert.Equal(t, []string{"1", "4", "5"}, items(q))
		assert.Equal(t, 3, q.len())
	})
	t.Run("every queued event in flight drops the new one", func(t *testing.T) {
		q := newQueue(2)
		gen := q.bump()
		pushN(t, q, 1, 2)
		_, ok := q.pin(5, gen)
		require.True(t, ok)
		n, queued, why := q.push([]byte("3"))
		assert.False(t, queued)
		assert.Equal(t, DropOverflow, why)
		assert.Equal(t, 1, n)
		assert.Equal(t, []string{"1", "2"}, items(q))
	})
	t.Run("ack, stale ack, unpin", func(t *testing.T) {
		q := newQueue(10)
		gen := q.bump()
		pushN(t, q, 1, 4)
		batch, ok := q.pin(2, gen)
		require.True(t, ok)
		assert.Len(t, batch, 2)
		assert.Equal(t, 4, q.len(), "len counts the pinned batch")

		_, ok = q.ack(gen - 1)
		assert.False(t, ok, "an ack of an old generation is ignored")
		assert.Equal(t, 4, q.len())

		q.unpin(gen)
		assert.Equal(t, []string{"1", "2", "3", "4"}, items(q), "unpin leaves the batch")
		assert.Zero(t, q.pinned)

		_, ok = q.pin(2, gen)
		require.True(t, ok)
		n, ok := q.ack(gen)
		require.True(t, ok)
		assert.Equal(t, 2, n)
		assert.Equal(t, []string{"3", "4"}, items(q))

		// A new generation takes over the pinned head.
		_, ok = q.pin(1, gen)
		require.True(t, ok)
		next := q.bump()
		_, ok = q.pin(1, gen)
		assert.False(t, ok, "a stale generation cannot pin")
		q.unpin(gen) // ignored
		assert.Equal(t, 1, q.pinned)
		batch, ok = q.pin(2, next)
		require.True(t, ok)
		assert.Equal(t, [][]byte{[]byte("3"), []byte("4")}, batch)
		assert.False(t, q.live(gen, func() { t.Fatal("ran for a stale generation") }))
		ran := false
		assert.True(t, q.live(next, func() { ran = true }))
		assert.True(t, ran)
	})
	t.Run("resize drops the oldest not in flight", func(t *testing.T) {
		q := newQueue(10)
		gen := q.bump()
		pushN(t, q, 1, 10)
		_, ok := q.pin(2, gen)
		require.True(t, ok)
		assert.Equal(t, 6, q.resize(4))
		assert.Equal(t, []string{"1", "2", "9", "10"}, items(q))
		assert.Equal(t, 2, q.resize(1), "the pinned batch is kept")
		assert.Equal(t, []string{"1", "2"}, items(q))
		assert.Zero(t, q.resize(10))
	})
	t.Run("closed queue refuses", func(t *testing.T) {
		q := newQueue(10)
		gen := q.bump()
		pushN(t, q, 1, 3)
		assert.Equal(t, 3, q.close(DropRemoved))
		assert.Zero(t, q.len())
		n, ok, why := q.push([]byte("x"))
		assert.False(t, ok)
		assert.Zero(t, n)
		assert.Equal(t, DropRemoved, why)
		_, ok = q.pin(1, q.gen)
		assert.False(t, ok)
		_, ok = q.ack(q.gen)
		assert.False(t, ok)
		assert.False(t, q.live(q.gen, func() {}))
		assert.Zero(t, q.close(DropShutdown), "a second close counts nothing")
		assert.NotEqual(t, gen, q.gen)
	})
	t.Run("arrivedEmpty", func(t *testing.T) {
		q := newQueue(10)
		gen := q.bump()
		assert.False(t, q.arrivedEmpty())
		pushN(t, q, 1, 1)
		assert.True(t, q.arrivedEmpty(), "the push found the queue empty")
		assert.False(t, q.arrivedEmpty(), "taken once")
		pushN(t, q, 2, 2)
		assert.False(t, q.arrivedEmpty(), "the push found an event queued")
		_, ok := q.pin(10, gen)
		require.True(t, ok)
		pushN(t, q, 3, 3)
		assert.False(t, q.arrivedEmpty(), "the pinned batch counts as queued")
		_, ok = q.pin(10, gen)
		require.True(t, ok)
		_, ok = q.ack(gen)
		require.True(t, ok)
		pushN(t, q, 4, 4)
		assert.True(t, q.arrivedEmpty(), "empty again after the ack")
	})
	t.Run("a limit below one is one", func(t *testing.T) {
		q := newQueue(0)
		pushN(t, q, 1, 2)
		assert.Equal(t, []string{"2"}, items(q))
	})
}

func TestQueueTries(t *testing.T) {
	strs := func(b [][]byte) []string {
		out := make([]string, len(b))
		for i, x := range b {
			out[i] = string(x)
		}
		return out
	}
	t.Run("a failed batch is retried as it was, until the ack", func(t *testing.T) {
		q := newQueue(10)
		gen := q.bump()
		pushN(t, q, 1, 3)
		batch, ok := q.pin(2, gen)
		require.True(t, ok)
		assert.Equal(t, []string{"1", "2"}, strs(batch))
		ran := false
		tries, ok := q.fail(gen, func() { ran = true })
		require.True(t, ok)
		assert.True(t, ran)
		assert.Equal(t, 1, tries)
		q.unpin(gen)
		pushN(t, q, 4, 4)
		batch, _ = q.pin(10, gen)
		assert.Equal(t, []string{"1", "2"}, strs(batch), "no event joins a failed batch")
		tries, _ = q.fail(gen, func() {})
		assert.Equal(t, 2, tries)
		assert.Equal(t, 2, q.headTries())
		n, ok := q.ack(gen)
		require.True(t, ok)
		assert.Equal(t, 2, n)
		assert.Zero(t, q.headTries(), "the ack resets the tries")
		batch, _ = q.pin(10, gen)
		assert.Equal(t, []string{"3", "4"}, strs(batch), "the next batch is whole again")
	})
	t.Run("a stale generation counts nothing", func(t *testing.T) {
		q := newQueue(10)
		gen := q.bump()
		pushN(t, q, 1, 1)
		_, _ = q.pin(1, gen)
		next := q.bump()
		ran := false
		_, ok := q.fail(gen, func() { ran = true })
		assert.False(t, ok)
		assert.False(t, ran)
		assert.Zero(t, q.headTries())
		_, _ = q.pin(1, next)
		_, ok = q.fail(next, func() {})
		require.True(t, ok)
		assert.Equal(t, 1, q.headTries(), "the tries belong to the queue, not the worker")
	})
	t.Run("an overflow that drops part of the batch keeps its tries", func(t *testing.T) {
		q := newQueue(10)
		gen := q.bump()
		pushN(t, q, 1, 4)
		_, _ = q.pin(3, gen)
		_, _ = q.fail(gen, func() {})
		q.unpin(gen)
		assert.Equal(t, 1, q.resize(3), "the oldest goes")
		assert.Equal(t, 1, q.headTries(), "the rest of the batch keeps its tries")
		batch, _ := q.pin(10, gen)
		assert.Equal(t, []string{"2", "3"}, strs(batch))
		q.unpin(gen)
		assert.Equal(t, 2, q.resize(1))
		assert.Zero(t, q.headTries(), "the whole batch went: a new head")
		batch, _ = q.pin(10, gen)
		assert.Equal(t, []string{"4"}, strs(batch))
	})
	t.Run("an overflow while the batch is in flight keeps it", func(t *testing.T) {
		q := newQueue(10)
		gen := q.bump()
		pushN(t, q, 1, 4)
		_, _ = q.pin(2, gen)
		_, _ = q.fail(gen, func() {})
		assert.Equal(t, 2, q.resize(2))
		assert.Equal(t, 1, q.headTries())
	})
	t.Run("close resets", func(t *testing.T) {
		q := newQueue(10)
		gen := q.bump()
		pushN(t, q, 1, 1)
		_, _ = q.pin(1, gen)
		_, _ = q.fail(gen, func() {})
		q.close(DropShutdown)
		assert.Zero(t, q.headTries())
	})
}
