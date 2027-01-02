package reviewworkspace

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestCacheMaintenanceOrderKeepsIndependentWork(t *testing.T) {
	first := errors.New("first cache failed")
	second := errors.New("second cache failed")
	var called []int
	n, err := maintainCachesInOrder(t.Context(), 6, func(i int) (bool, error) {
		called = append(called, i)
		switch i {
		case 0:
			return false, &cacheLocalMaintenanceError{first}
		case 1:
			return false, errCachesBusy
		case 2:
			return true, nil
		case 3:
			return false, errCacheWriterUnproven
		case 4:
			return false, &cacheLocalMaintenanceError{second}
		default:
			return true, nil
		}
	})
	if n != 2 || !slices.Equal(called, []int{0, 1, 2, 3, 4, 5}) ||
		!errors.Is(err, first) || !errors.Is(err, second) ||
		!errors.Is(err, errCacheWriterUnproven) || errors.Is(err, errCachesBusy) {
		t.Fatalf("wrong count, independent visits, or report: %d %v %v", n, called, err)
	}
}

func TestCacheMaintenanceOrderSharedFailureStopsPass(t *testing.T) {
	first := errors.New("cache-local failure")
	shared := errors.New("shared maintenance failure")
	var called []int
	n, err := maintainCachesInOrder(t.Context(), 4, func(i int) (bool, error) {
		called = append(called, i)
		if i == 0 {
			return false, &cacheLocalMaintenanceError{first}
		}
		return false, shared
	})
	if n != 0 || !slices.Equal(called, []int{0, 1}) || !errors.Is(err, first) || !errors.Is(err, shared) {
		t.Fatalf("shared failure failed to stop: %d %v %v", n, called, err)
	}
}

func TestCacheMaintenanceOrderContextCancellationStopsPass(t *testing.T) {
	for _, count := range []int{1, 2} {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		n, err := maintainCachesInOrder(ctx, count, func(int) (bool, error) {
			calls++
			cancel()
			return false, &cacheLocalMaintenanceError{context.Canceled}
		})
		if n != 0 || calls != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation failed to stop: %d %d %v", n, calls, err)
		}
	}
}

func TestCacheMaintenanceOrderBusyOnlyKeepsRetry(t *testing.T) {
	n, err := maintainCachesInOrder(t.Context(), 2, func(i int) (bool, error) {
		if i == 0 {
			return false, errCachesBusy
		}
		return true, nil
	})
	if n != 1 || !errors.Is(err, errCachesBusy) {
		t.Fatalf("busy retry lost: %d %v", n, err)
	}
}

func TestCacheMaintenanceOrderCancellationAtLastVisit(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n, err := maintainCachesInOrder(ctx, 1, func(int) (bool, error) {
		cancel()
		return true, nil
	})
	if n != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("last visit cancellation lost: %d %v", n, err)
	}
}
