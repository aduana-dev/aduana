package main

import "testing"

// The platform sends the scans it has no answer to each time the agent connects. After a
// short disconnection the agent is still following them, and must not start them twice.
func TestAScanSentTwiceIsFollowedOnce(t *testing.T) {
	a := &agent{}
	if !a.followScan("one") {
		t.Fatal("a new scan wasn't followed")
	}
	if a.followScan("one") {
		t.Fatal("a scan under way was started again")
	}
	if !a.followScan("two") {
		t.Fatal("another scan wasn't followed")
	}
	a.scanDone("one")
	if !a.followScan("one") {
		t.Fatal("a scan whose result may not have arrived can't be run again")
	}
}
