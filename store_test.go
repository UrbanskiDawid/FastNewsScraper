package main

import (
	"testing"
	"time"
)

func TestStoreSurvivesRestart(t *testing.T) {
	dir, now := t.TempDir(), time.Now().Truncate(time.Second)
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b := s.batch()
	if first, _ := s.firstSeen(b, "x.com", "x.com/a", now); !first {
		t.Fatal("first sighting not first")
	}
	if first, _ := s.firstSeen(b, "x.com", "x.com/a", now); first {
		t.Fatal("second sighting in the same batch counted as first")
	}
	if err := s.commit(b, "x.com", map[string]int{"polls": 3}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if first, _ := s.firstSeen(s.batch(), "x.com", "x.com/a", now); first {
		t.Fatal("a seen key was forgotten")
	}
	var st map[string]int
	if ok, err := s.load("x.com", &st); !ok || err != nil || st["polls"] != 3 {
		t.Fatalf("state %v ok=%v err=%v", st, ok, err)
	}
}
