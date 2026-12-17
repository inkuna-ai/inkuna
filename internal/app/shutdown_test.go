package app

import (
	"context"
	"testing"
	"time"
)

func TestReserveRunSynchronizesWithShutdown(t *testing.T) {
	t.Parallel()

	t.Run("drain waits for reserved work before closing", func(t *testing.T) {
		t.Parallel()
		service := &Service{}
		reservation, ok := service.reserveRun()
		if !ok {
			t.Fatal("reserveRun before shutdown should succeed")
		}
		started := make(chan struct{})
		release := make(chan struct{})
		sawCancelling := make(chan bool, 1)
		reservation.launch(func() {
			close(started)
			<-release
			sawCancelling <- service.cancelling.Load()
		})
		<-started

		done := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done <- ShutdownWithPolicy(service, ctx, true, nil)
		}()

		// Wait until ShutdownWithPolicy has marked closing.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && !service.closing.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		if extra, ok := service.reserveRun(); ok {
			extra.release()
			t.Fatal("reserveRun after shutdown began must fail")
		}
		select {
		case err := <-done:
			t.Fatalf("ShutdownWithPolicy(drain) returned before reserved work finished: %v", err)
		default:
		}

		close(release)
		if err := <-done; err != nil {
			t.Fatalf("ShutdownWithPolicy(drain) = %v, want nil", err)
		}
		if <-sawCancelling {
			t.Fatal("drain shutdown set cancelling before deadline expired")
		}
	})

	t.Run("cancel sets cancelling and waits for reserved work", func(t *testing.T) {
		t.Parallel()
		service := &Service{}
		reservation, ok := service.reserveRun()
		if !ok {
			t.Fatal("reserveRun before shutdown should succeed")
		}

		done := make(chan error, 1)
		go func() {
			done <- ShutdownWithPolicy(service, context.Background(), false, nil)
		}()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && !service.cancelling.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		if !service.cancelling.Load() {
			t.Fatal("cancel shutdown did not set cancelling")
		}
		select {
		case err := <-done:
			t.Fatalf("ShutdownWithPolicy(cancel) returned while reservation was still held: %v", err)
		default:
		}

		reservation.release()
		if err := <-done; err != nil {
			t.Fatalf("ShutdownWithPolicy(cancel) = %v, want nil", err)
		}
	})

	t.Run("forked companion work stays tracked after shutdown starts", func(t *testing.T) {
		t.Parallel()
		service := &Service{}
		parent, ok := service.reserveRun()
		if !ok {
			t.Fatal("reserveRun before shutdown should succeed")
		}

		done := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done <- ShutdownWithPolicy(service, ctx, true, nil)
		}()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && !service.closing.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		if !service.closing.Load() {
			t.Fatal("drain shutdown did not set closing")
		}

		// Fork companion work (such as approved tracker changes) while parent
		// still holds runsWG > 0, then release parent first.
		companionRelease := make(chan struct{})
		companionDone := make(chan struct{})
		child := parent.fork()
		child.launch(func() {
			<-companionRelease
			close(companionDone)
		})
		parent.release()

		select {
		case err := <-done:
			t.Fatalf("ShutdownWithPolicy(drain) returned before forked companion work finished: %v", err)
		case <-time.After(50 * time.Millisecond):
		}

		close(companionRelease)
		<-companionDone
		if err := <-done; err != nil {
			t.Fatalf("ShutdownWithPolicy(drain) = %v, want nil", err)
		}
	})
}
