package store_test

import (
	"testing"
	"time"

	"asterism/internal/domain"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

func TestArchiveThread(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		reg(t, s, "carol")
		th, tk := groupRequest(t, s, "alice", 3600)

		// An open task: the thread cannot be archived yet.
		_, err := s.ArchiveThread(ctx, "alice", th.ID)
		wantCode(t, err, "invalid_transition")

		clk.Advance(time.Second)
		must3(s.Transition(ctx, "bob", tk.ID, domain.Accept, ""))
		must3(s.Transition(ctx, "bob", tk.ID, domain.Complete, "done"))
		clk.Advance(time.Second)

		// Only members can archive it.
		_, err = s.ArchiveThread(ctx, "carol", th.ID)
		wantCode(t, err, "not_found")

		got := must(s.ArchiveThread(ctx, "alice", th.ID))
		if got.ArchivedAt == nil || !got.ArchivedAt.Equal(clk.Now().Truncate(time.Millisecond)) {
			t.Fatalf("archive: %+v", got.ArchivedAt)
		}
		archived := func(who string) bool {
			t.Helper()
			l := must(s.ListThreads(ctx, who, 10))
			if len(l) != 1 {
				t.Fatalf("%s sees %d threads", who, len(l))
			}
			one := must(s.ThreadByID(ctx, who, th.ID))
			full, _, _, err := s.GetThread(ctx, who, th.ID)
			if err != nil {
				t.Fatal(err)
			}
			if (l[0].ArchivedAt != nil) != (one.ArchivedAt != nil) || (one.ArchivedAt != nil) != (full.ArchivedAt != nil) {
				t.Fatalf("%s: list, ThreadByID and GetThread disagree", who)
			}
			return l[0].ArchivedAt != nil
		}
		if !archived("alice") || archived("bob") {
			t.Fatal("archiving is for the caller only")
		}
		// Archiving again is fine.
		must(s.ArchiveThread(ctx, "alice", th.ID))

		// Something new in the thread brings it back.
		clk.Advance(time.Second)
		must3(s.PostMessage(ctx, "bob", th.ID, store.NewMessage{Kind: domain.Request, Body: "again", TTLSeconds: 60}))
		if archived("alice") {
			t.Fatal("new activity must unarchive")
		}

		// Unarchive, also when it is not archived.
		th2, tk2 := groupRequest(t, s, "alice", 3600)
		must3(s.Transition(ctx, "alice", tk2.ID, domain.Cancel, ""))
		clk.Advance(time.Second)
		must(s.ArchiveThread(ctx, "alice", th2.ID))
		if got := must(s.UnarchiveThread(ctx, "alice", th2.ID)); got.ArchivedAt != nil {
			t.Fatal("unarchive must clear ArchivedAt")
		}
		if got := must(s.ThreadByID(ctx, "alice", th2.ID)); got.ArchivedAt != nil {
			t.Fatal("still archived")
		}
		must(s.UnarchiveThread(ctx, "alice", th2.ID))
		_, err = s.UnarchiveThread(ctx, "carol", th2.ID)
		wantCode(t, err, "not_found")
	})
}

func TestAutoArchive(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		s.AutoArchive = 7 * 24 * time.Hour
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		state := func(who, id string) (archived, auto bool) {
			t.Helper()
			one := must(s.ThreadByID(ctx, who, id))
			var listed *domain.Thread
			for _, th := range must(s.ListThreads(ctx, who, 50)) {
				if th.ID == id {
					listed = &th
				}
			}
			if listed == nil || (listed.ArchivedAt != nil) != (one.ArchivedAt != nil) || listed.ArchivedAuto != one.ArchivedAuto {
				t.Fatalf("%s: list and ThreadByID disagree: %+v %+v", who, listed, one)
			}
			return one.ArchivedAt != nil, one.ArchivedAuto
		}

		// An open task keeps the thread in the list however old it is.
		open, otk := groupRequest(t, s, "alice", 3600)
		tk, _ := must3(s.Transition(ctx, "bob", otk.ID, domain.Accept, ""))
		clk.Advance(30 * 24 * time.Hour)
		if a, _ := state("alice", open.ID); a {
			t.Fatal("a thread with a working task was archived")
		}
		must3(s.Transition(ctx, "bob", tk.ID, domain.Complete, "done")) // ends it, and that is activity

		// Still for less than a week: not archived; a week: archived for everyone.
		clk.Advance(7*24*time.Hour - time.Minute)
		if a, _ := state("alice", open.ID); a {
			t.Fatal("archived before a week")
		}
		clk.Advance(time.Minute)
		for _, who := range []string{"alice", "bob"} {
			if a, auto := state(who, open.ID); !a || !auto {
				t.Fatalf("%s: not archived after a week (%v %v)", who, a, auto)
			}
		}

		// Unarchiving by hand gives it another week, for that member only.
		if got := must(s.UnarchiveThread(ctx, "alice", open.ID)); got.ArchivedAt != nil {
			t.Fatal("unarchive kept it archived")
		}
		if a, _ := state("bob", open.ID); !a {
			t.Fatal("alice's unarchive changed bob's view")
		}
		clk.Advance(6 * 24 * time.Hour)
		if a, _ := state("alice", open.ID); a {
			t.Fatal("archived again before a week from the unarchive")
		}
		clk.Advance(24 * time.Hour)
		if a, auto := state("alice", open.ID); !a || !auto {
			t.Fatal("not archived a week after the unarchive")
		}

		// Activity brings it back for everyone.
		must3(s.PostMessage(ctx, "alice", open.ID, store.NewMessage{Kind: domain.Request, Body: "again", TTLSeconds: 60}))
		for _, who := range []string{"alice", "bob"} {
			if a, _ := state(who, open.ID); a {
				t.Fatalf("%s: still archived after new activity", who)
			}
		}

		// Off: nothing is archived by itself.
		s.AutoArchive = 0
		done, dtk := groupRequest(t, s, "alice", 3600)
		must3(s.Transition(ctx, "alice", dtk.ID, domain.Cancel, ""))
		clk.Advance(365 * 24 * time.Hour)
		if a, _ := state("alice", done.ID); a {
			t.Fatal("archived with AutoArchive off")
		}
	})
}

// Expiring a request is activity: the thread is archived only after the whole
// wait counted from the expiry, and not at the end of the wait counted from
// the last message.
func TestAutoArchiveAfterExpiry(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		s.AutoArchive = time.Hour
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		th, _ := groupRequest(t, s, "alice", 3600) // ttl 1h
		clk.Advance(time.Hour + time.Minute)
		if n, err := s.ExpireDue(ctx); err != nil || n != 1 {
			t.Fatalf("expire: %d %v", n, err)
		}
		// The last message is older than the wait, but the expiry is not.
		if got := must(s.ThreadByID(ctx, "alice", th.ID)); got.ArchivedAt != nil {
			t.Fatal("archived right after the expiry")
		}
		clk.Advance(time.Hour - time.Second)
		if got := must(s.ThreadByID(ctx, "alice", th.ID)); got.ArchivedAt != nil {
			t.Fatal("archived before the wait from the expiry ended")
		}
		clk.Advance(time.Second)
		if got := must(s.ThreadByID(ctx, "alice", th.ID)); got.ArchivedAt == nil || !got.ArchivedAuto {
			t.Fatal("not archived after the wait from the expiry")
		}
	})
}

// Archiving and, in the same millisecond, a new message: the thread is back.
func TestArchiveThenMessageSameMillisecond(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		th, tk := groupRequest(t, s, "alice", 3600)
		must3(s.Transition(ctx, "alice", tk.ID, domain.Cancel, ""))
		clk.Advance(time.Second)
		if got := must(s.ArchiveThread(ctx, "alice", th.ID)); got.ArchivedAt == nil {
			t.Fatal("not archived")
		}
		must3(s.PostMessage(ctx, "bob", th.ID, store.NewMessage{Kind: domain.Request, Body: "again", TTLSeconds: 60}))
		if got := must(s.ThreadByID(ctx, "alice", th.ID)); got.ArchivedAt != nil {
			t.Fatal("a message in the same millisecond left the thread archived")
		}
	})
}
