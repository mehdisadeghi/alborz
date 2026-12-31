package web

import (
	"testing"

	"git.mehdix.org/alborz/pim/dav"
)

// An object page's rail marks the collection the object belongs to, so the
// collection, not the account heading, reads as current.
func TestMarkOnlyMarksTheObjectsCollection(t *testing.T) {
	rail := Rail{Items: []dav.Collection{
		{Path: "/calendars/work", Account: "a@test.localdomain"},
		{Path: "/calendars/personal", Account: "a@test.localdomain"},
		{Path: "/calendars/work", Account: "b@test.localdomain"},
	}}
	rail.MarkOnly(&dav.Collection{Path: "/calendars/work", Account: "b@test.localdomain"})
	if !rail.Items[2].Only {
		t.Error("the object's collection is not marked")
	}
	for i := range 2 {
		if rail.Items[i].Only {
			t.Errorf("item %d marked, want only the object's collection", i)
		}
	}
	rail.MarkOnly(nil) // a page of no collection marks nothing
}

// A collection opened through a single login names no account; its path
// alone decides which rail item is the object's.
func TestMarkOnlyMatchesPathWhenAccountUnnamed(t *testing.T) {
	rail := Rail{Items: []dav.Collection{
		{Path: "/calendars/work", Account: "a@test.localdomain"},
		{Path: "/calendars/personal", Account: "a@test.localdomain"},
	}}
	rail.MarkOnly(&dav.Collection{Path: "/calendars/personal"})
	if !rail.Items[1].Only || rail.Items[0].Only {
		t.Fatalf("Only = %v, %v; want only the second item marked", rail.Items[0].Only, rail.Items[1].Only)
	}
}
