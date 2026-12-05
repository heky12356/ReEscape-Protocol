package storage

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAutonomousReservationSerializesAndReleases(t *testing.T) {
	p := queryTestPersistence(t)
	ctx := context.Background()
	now := time.Now()
	var wg sync.WaitGroup
	var reserved atomic.Int32
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ok, err := p.ReserveGroupTurn(ctx, 42, int64(i+1), fmt.Sprint(i), 6, 120*time.Second, now)
			if err != nil {
				t.Error(err)
			}
			if ok {
				reserved.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if reserved.Load() != 1 {
		t.Fatalf("reserved %d simultaneous turns", reserved.Load())
	}
	var winner string
	if err := p.Database().QueryRow("SELECT turn_id FROM group_turns WHERE status='reserved'").Scan(&winner); err != nil {
		t.Fatal(err)
	}
	if err := p.FinishAutonomousTurn(ctx, winner, false, now); err != nil {
		t.Fatal(err)
	}
	if n, err := p.AutonomousTurnsLastHour(ctx, 42, now); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	ok, err := p.ReserveGroupTurn(ctx, 42, 99, "next", 6, 120*time.Second, now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := p.FinishAutonomousTurn(ctx, "next", true, now); err != nil {
		t.Fatal(err)
	}
	if err := p.FinishAutonomousTurn(ctx, "next", true, now); err != nil {
		t.Fatal(err)
	}
	if n, err := p.AutonomousTurnsLastHour(ctx, 42, now); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if ok, err := p.ReserveGroupTurn(ctx, 42, 100, "cooldown", 6, 120*time.Second, now.Add(119*time.Second)); err != nil || ok {
		t.Fatal("cooldown", ok, err)
	}
	if ok, err := p.ReserveGroupTurn(ctx, 42, 101, "hour-limit", 1, 0, now.Add(121*time.Second)); err != nil || ok {
		t.Fatal("hour budget", ok, err)
	}
	if ok, err := p.ReserveGroupTurn(ctx, 42, 102, "after-hour", 1, 0, now.Add(time.Hour)); err != nil || !ok {
		t.Fatal(ok, err)
	}
}

func TestAutonomousRecoveryDoesNotReplayUncertainTurn(t *testing.T) {
	p := queryTestPersistence(t)
	ctx := context.Background()
	now := time.Now()
	if ok, err := p.ReserveGroupTurn(ctx, 42, 1, "original", 6, 0, now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := p.RecoverAutonomousTurns(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.ReserveGroupTurn(ctx, 42, 1, "retry", 6, 0, now); err != nil || ok {
		t.Fatal("replayed uncertain target", ok, err)
	}
	if ok, err := p.ReserveGroupTurn(ctx, 42, 2, "new-target", 6, 0, now); err != nil || !ok {
		t.Fatal(ok, err)
	}
}
