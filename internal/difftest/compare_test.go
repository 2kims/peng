//go:build pengoracle

package difftest

import "testing"

func TestCompareSnapshots_ReadErrorRootsReplaced(t *testing.T) {
	ra, rb := NewRoots("/tmp/a"), NewRoots("/tmp/b")
	diffs := func(a, b *Snapshot) []string {
		var got []string
		compareSnapshots(a, b, ra, rb, func(string) func(string, string, string) {
			return func(path, av, bv string) { got = append(got, path+": "+av+" | "+bv) }
		})
		return got
	}
	same := diffs(&Snapshot{Exists: true, ReadError: "open /tmp/a/db: denied"},
		&Snapshot{Exists: true, ReadError: "open /tmp/b/db: denied"})
	if len(same) != 0 {
		t.Errorf("same failure under different roots: %v", same)
	}
	other := diffs(&Snapshot{Exists: true, ReadError: "open /tmp/a/db: denied"},
		&Snapshot{Exists: true, ReadError: "open /tmp/b/db: busy"})
	if len(other) != 1 {
		t.Errorf("different failures: got %v, want one difference", other)
	}
	if one := diffs(&Snapshot{}, nil); len(one) != 1 {
		t.Errorf("snapshot on one side only: got %v, want one difference", one)
	}
}
