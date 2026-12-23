package soak_test

// boundCases11g are the cases of the bounds that Task 11g files.
func boundCases11g() []boundCase {
	return pendingCases(
		"rss-growth", "heap-growth", "goroutine-growth", "fd-growth", "thread-growth", "cpu-growth", "cpu",
		"child-rss-growth", "child-cpu-growth", "child-thread-growth", "hub-subscriber-growth", "series-growth",
		"trend-days",
	)
}
