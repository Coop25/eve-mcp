package store

import (
	"errors"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func TestReplaceSkills_ReplacesNotAppends(t *testing.T) {
	s := newStore(t)
	addChar(t, s, 7, "Zed")
	addChar(t, s, 8, "Other")
	must(t, s.ReplaceSkills(ctx, 8, SkillSet{TotalSP: 5, Rows: []SkillRow{{SkillID: 1, TrainedLevel: 1, ActiveLevel: 1, SP: 5}}, UpdatedAt: t0}))
	must(t, s.ReplaceSkills(ctx, 7, SkillSet{TotalSP: 1, Rows: []SkillRow{{SkillID: 1}, {SkillID: 2}, {SkillID: 3}}, UpdatedAt: t0}))
	want := SkillSet{TotalSP: 300, UnallocatedSP: 40, UpdatedAt: t0.Add(time.Hour), Rows: []SkillRow{
		{SkillID: 2, TrainedLevel: 5, ActiveLevel: 4, SP: 256000}, {SkillID: 9, TrainedLevel: 1, ActiveLevel: 1, SP: 250}}}
	must(t, s.ReplaceSkills(ctx, 7, want))
	got, err := s.Skills(ctx, 7)
	must(t, err)
	if got.TotalSP != 300 || got.UnallocatedSP != 40 || !got.UpdatedAt.Equal(want.UpdatedAt) || !slices.Equal(got.Rows, want.Rows) {
		t.Errorf("got %+v", got)
	}
	if other, err := s.Skills(ctx, 8); err != nil || len(other.Rows) != 1 {
		t.Errorf("other character changed: %+v %v", other, err)
	}
}

func TestSkills_NeverSynced(t *testing.T) {
	s := newStore(t)
	addChar(t, s, 7, "Zed")
	if _, err := s.Skills(ctx, 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("Skills: %v", err)
	}
	if _, err := s.Attributes(ctx, 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("Attributes: %v", err)
	}
	if _, _, err := s.Queue(ctx, 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("Queue: %v", err)
	}
}

func TestAttributes_RoundTrip(t *testing.T) {
	s := newStore(t)
	addChar(t, s, 7, "Zed")
	must(t, s.SetAttributes(ctx, 7, Attributes{1, 1, 1, 1, 1, t0}))
	want := Attributes{Charisma: 17, Intelligence: 18, Memory: 19, Perception: 27, Willpower: 21, UpdatedAt: t0}
	must(t, s.SetAttributes(ctx, 7, want))
	if got, err := s.Attributes(ctx, 7); err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestQueue_PausedEntriesHaveNilDates(t *testing.T) {
	s := newStore(t)
	addChar(t, s, 7, "Zed")
	start, end := t0, t0.Add(time.Hour)
	must(t, s.ReplaceQueue(ctx, 7, []QueueEntry{
		{Position: 1, SkillID: 2, FinishedLevel: 4},
		{Position: 0, SkillID: 1, FinishedLevel: 5, StartDate: &start, FinishDate: &end, LevelStartSP: 1, LevelEndSP: 2, TrainingStartSP: 3},
	}, t0))
	q, at, err := s.Queue(ctx, 7)
	must(t, err)
	if len(q) != 2 || !at.Equal(t0) || q[0].SkillID != 1 || !q[0].FinishDate.Equal(end) || !q[0].StartDate.Equal(start) ||
		q[0].LevelStartSP != 1 || q[0].LevelEndSP != 2 || q[0].TrainingStartSP != 3 {
		t.Fatalf("got %+v at %v", q, at)
	}
	if q[1].StartDate != nil || q[1].FinishDate != nil {
		t.Error("paused entry has dates")
	}
	must(t, s.ReplaceQueue(ctx, 7, nil, t0.Add(time.Minute)))
	if q, at, err := s.Queue(ctx, 7); err != nil || len(q) != 0 || !at.Equal(t0.Add(time.Minute)) {
		t.Errorf("empty queue: %v %v %v", q, at, err)
	}
}
