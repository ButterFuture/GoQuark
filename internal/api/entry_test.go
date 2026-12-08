package api

import (
	"fmt"
	"testing"
)

// A listing row as the drive sends it: JSON numbers arrive as float64 and
// updated_at is in milliseconds.
func TestEntryFromRowUpdatedIsUnixSeconds(t *testing.T) {
	e := entryFromRow(map[string]any{
		"fid":        "f1",
		"file_name":  "a.bin",
		"size":       float64(42),
		"dir":        false,
		"file_type":  float64(1),
		"updated_at": float64(1796005271530),
	})
	if e.Updated != 1796005271 {
		t.Fatalf("Updated = %d, want 1796005271", e.Updated)
	}
	if e.FID != "f1" || e.Name != "a.bin" || e.Size != 42 || e.Dir {
		t.Fatalf("unexpected entry: %+v", e)
	}
	if got := entryFromRow(map[string]any{"fid": "d", "file_type": float64(0)}); got.Updated != 0 || !got.Dir {
		t.Fatalf("row without updated_at: %+v", got)
	}
}

// fakeDir serves n entries named f0..f(n-1) in pages of at most cap, however
// many are asked for: the drive may hand out fewer than the requested size.
func fakeDir(n, cap int, calls *int) pager {
	return func(page int) ([]FileEntry, int, error) {
		*calls++
		start := (page - 1) * cap
		var out []FileEntry
		for i := start; i < start+cap && i < n; i++ {
			out = append(out, FileEntry{FID: fmt.Sprintf("id%d", i), Name: fmt.Sprintf("f%d", i)})
		}
		return out, n, nil
	}
}

func TestCollectAllReadsEveryPage(t *testing.T) {
	calls := 0
	got, err := collectAll(fakeDir(450, 100, &calls))
	if err != nil || len(got) != 450 {
		t.Fatalf("got %d entries, err %v; want 450", len(got), err)
	}
	if calls != 5 {
		t.Fatalf("%d requests, want 5 (stops at the total)", calls)
	}
}

// Without a total the walk ends on the first page that brings nothing new,
// also when the drive keeps returning the same page.
func TestCollectAllStopsWithoutTotal(t *testing.T) {
	calls := 0
	inner := fakeDir(250, 100, &calls)
	got, err := collectAll(func(page int) ([]FileEntry, int, error) {
		e, _, err := inner(page)
		return e, 0, err
	})
	if err != nil || len(got) != 250 || calls != 4 {
		t.Fatalf("got %d entries in %d requests, err %v; want 250 in 4", len(got), calls, err)
	}
	same := func(int) ([]FileEntry, int, error) { return []FileEntry{{FID: "x", Name: "x"}}, 0, nil }
	if got, err := collectAll(same); err != nil || len(got) != 1 {
		t.Fatalf("repeating page: %d entries, err %v", len(got), err)
	}
}

func TestFindInDirLooksPastTheFirstPage(t *testing.T) {
	calls := 0
	e, found, err := findInDir(fakeDir(450, 200, &calls), "f430")
	if err != nil || !found || e.FID != "id430" {
		t.Fatalf("found=%v entry=%+v err=%v", found, e, err)
	}
	if calls != 3 {
		t.Fatalf("%d requests, want 3", calls)
	}
	calls = 0
	if _, found, _ := findInDir(fakeDir(450, 200, &calls), "f7"); !found || calls != 1 {
		t.Fatalf("first-page hit: found=%v after %d requests", found, calls)
	}
	if _, found, err := findInDir(fakeDir(450, 200, &calls), "nope"); found || err != nil {
		t.Fatalf("missing name: found=%v err=%v", found, err)
	}
}
