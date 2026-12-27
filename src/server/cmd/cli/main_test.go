package main

import "testing"

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"migrate"}, {"migrate", "reset"}, {"other", "up"}} {
		if run(t.Context(), args) == nil {
			t.Fatal(args)
		}
	}
}
