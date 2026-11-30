package worldtbs

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func openTestLedger(t *testing.T, dir string, seeds []Unit) *FileStore {
	t.Helper()
	f, err := OpenFileStore(dir, seeds)
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func closeTestLedger(t *testing.T, f *FileStore) {
	t.Helper()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
func ledgerBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func replaceTestBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}
func TestLedgerFileReopenAndConflict(t *testing.T) {
	dir := t.TempDir()
	seeds, p, a, b := ledgerFixture()
	f := openTestLedger(t, dir, seeds)
	if other, err := OpenFileStore(dir, nil); err == nil {
		other.Close()
		t.Fatal("second active writer")
	}
	if _, err := f.Begin(p); err != nil {
		t.Fatal(err)
	}
	if err := f.Commit(p.ID, b); err != nil {
		t.Fatal(err)
	}
	head := filepath.Join(dir, headName)
	wal := filepath.Join(dir, ledgerName)
	beforeHead, beforeWal := ledgerBytes(t, head), ledgerBytes(t, wal)
	bad := a
	bad.Unit.Zone++
	if err := f.Commit(p.ID, bad); err == nil {
		t.Fatal("bad route")
	}
	if err := f.Commit(p.ID, b); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeHead, ledgerBytes(t, head)) || !bytes.Equal(beforeWal, ledgerBytes(t, wal)) {
		t.Fatal("invalid/duplicate commit wrote a record")
	}
	closeTestLedger(t, f)
	if _, err := f.Begin(p); err == nil {
		t.Fatal("closed store allowed submit")
	}
	closeTestLedger(t, f)
	if other, err := OpenFileStore(dir, seeds); err == nil {
		other.Close()
		t.Fatal("reseeded live history")
	}
	f = openTestLedger(t, dir, nil)
	defer f.Close()
	xs := f.PendingPlans()
	if len(xs) != 1 || xs[0].RuleID != "custom.v1" || xs[0].ID != p.ID {
		t.Fatal(xs)
	}
	changed := p
	changed.RuleID = "custom.v2"
	if _, err := f.Begin(changed); err == nil {
		t.Fatal("reopened under different rules")
	}
	orig, err := f.Begin(xs[0])
	if err != nil || orig[2] != seeds[1] {
		t.Fatal(orig, err)
	}
	got, ok := f.Lookup(2)
	if !ok || got != b.Unit {
		t.Fatal(got)
	}
	rows, done := f.Results(p.ID)
	if len(rows) != 1 || done || rows[0].Facts[0] != b.Facts[0] {
		t.Fatal(rows, done)
	}
	if err = f.Commit(p.ID, a); err != nil {
		t.Fatal(err)
	}
}
func TestLedgerFailedHeadPublicationAndRecovery(t *testing.T) {
	dir := t.TempDir()
	us, p, _, out := ledgerFixture()
	f := openTestLedger(t, dir, us)
	if _, err := f.Begin(p); err != nil {
		t.Fatal(err)
	}
	head, wal := filepath.Join(dir, headName), filepath.Join(dir, ledgerName)
	oldHead, oldWal := ledgerBytes(t, head), ledgerBytes(t, wal)
	// Force the next-head create to fail AFTER the complete journal append was synced.
	replaceTestBytes(t, filepath.Join(dir, nextName), []byte("interrupted next-head"))
	if err := f.Commit(p.ID, out); err == nil {
		t.Fatal("false durable success")
	}
	if !bytes.Equal(oldHead, ledgerBytes(t, head)) || len(ledgerBytes(t, wal)) <= len(oldWal) {
		t.Fatal("failure was not between synced append and head publication")
	}
	if u, _ := f.Lookup(2); u != us[1] {
		t.Fatal("state visible without committed head", u)
	}
	if r, done := f.Results(p.ID); len(r) != 0 || done {
		t.Fatal(r, done)
	}
	if _, err := f.Begin(p); err == nil {
		t.Fatal("failed writer was not fenced")
	}
	closeTestLedger(t, f)
	f = openTestLedger(t, dir, nil)
	if !bytes.Equal(oldWal, ledgerBytes(t, wal)) {
		t.Fatal("did not discard ONLY the uncommitted suffix")
	}
	if len(f.PendingPlans()) != 1 {
		t.Fatal("lost recovery evidence")
	}
	if err := f.Commit(p.ID, out); err != nil {
		t.Fatal(err)
	}
	closeTestLedger(t, f)
	f = openTestLedger(t, dir, nil)
	defer f.Close()
	if rows, _ := f.Results(p.ID); len(rows) != 1 || rows[0].Unit != out.Unit {
		t.Fatal(rows)
	}
}
func TestLedgerCommittedCorruptionFailsClosed(t *testing.T) {
	for _, kind := range []string{"payload", "partial-frame", "whole-frame", "head-digest", "head-truncated", "missing-head", "missing-both", "frame-length"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			us, p, _, out := ledgerFixture()
			f := openTestLedger(t, dir, us)
			if _, err := f.Begin(p); err != nil {
				t.Fatal(err)
			}
			prior := f.file.end
			if err := f.Commit(p.ID, out); err != nil {
				t.Fatal(err)
			}
			closeTestLedger(t, f)
			head, wal := filepath.Join(dir, headName), filepath.Join(dir, ledgerName)
			j := ledgerBytes(t, wal)
			h := ledgerBytes(t, head)
			var err error
			switch kind {
			case "payload":
				j[len(j)-1] ^= 1
				replaceTestBytes(t, wal, j)
			case "frame-length":
				for i := 0; i < 4; i++ {
					j[prior+int64(i)] = 0xff
				}
				replaceTestBytes(t, wal, j)
			case "partial-frame":
				err = os.Truncate(wal, int64(len(j)-1))
			case "whole-frame":
				err = os.Truncate(wal, prior)
			case "head-digest":
				h[len(h)-1] ^= 1
				replaceTestBytes(t, head, h)
			case "head-truncated":
				err = os.Truncate(head, 3)
			case "missing-head":
				err = os.Remove(head)
			case "missing-both":
				if err = os.Remove(head); err == nil {
					err = os.Remove(wal)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, seeds := range [][]Unit{nil, us} {
				if x, e := OpenFileStore(dir, seeds); e == nil {
					x.Close()
					t.Fatal("silently rolled back or reseeded damaged evidence")
				}
			}
		})
	}
}
func TestLedgerDoesNotUseUnrelatedDirectory(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "other")
	replaceTestBytes(t, keep, []byte("keep me"))
	if f, e := OpenFileStore(dir, nil); e == nil {
		f.Close()
		t.Fatal("initialized in nonempty directory")
	}
	if string(ledgerBytes(t, keep)) != "keep me" {
		t.Fatal("changed unrelated data")
	}
}
