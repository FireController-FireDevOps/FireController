package mcpadapter

import (
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
)

func TestRemoteProviderWaitAdmissionExcludesSetupAllowance(t *testing.T) {
	remote := &remoteMCP{waits: make(chan struct{}, remoteWaits), actionsReads: make(chan struct{}, remoteActionsReads)}
	for len(remote.waits) < cap(remote.waits) {
		remote.waits <- struct{}{}
	}
	for _, name := range []string{"review_source_refresh", "review_start", "review_selection_read", "review_request", "review_operation_read", "review_checkpoint_publish", "review_checkpoint_recover"} {
		for _, seconds := range []int{0, 2, 3, 10, 11, 60} {
			args := arguments{reviewSourceWait: seconds}
			dispatch, admission := toolWaitBudgets(name, args)
			want := 5 * time.Second
			if seconds > 2 {
				want = time.Duration(seconds+5) * time.Second
			}
			if dispatch != want+10*time.Second || admission != max(want, 15*time.Second) {
				t.Fatalf("%s %d: dispatch=%s admission=%s", name, seconds, dispatch, admission)
			}
			got := remote.waitPool(name, admission, false)
			if seconds <= 10 && got != nil || seconds > 10 && got != remote.waits {
				t.Fatalf("%s %d: selected wait pool %v", name, seconds, got)
			}
		}
	}
	for _, name := range []string{"wait_for_ci", "wait_for_messages", "actions_run_read", "inbox_events", "inbox_list"} {
		_, admission := toolWaitBudgets(name, arguments{reviewSourceWait: 30, messageWaitSeconds: 25})
		got := remote.waitPool(name, admission, name == "inbox_events")
		want := remote.waits
		if name == "actions_run_read" {
			want = remote.actionsReads
		} else if name == "inbox_list" {
			want = nil
		}
		if got != want {
			t.Fatalf("%s: selected %v want %v", name, got, want)
		}
	}
}

func TestPagePictureDispatchIncludesIdentitySetupWithoutChangingAdmission(t *testing.T) {
	remote := &remoteMCP{waits: make(chan struct{}, remoteWaits), pagePictureSlots: make(chan struct{}, remotePagePictures)}
	dispatch, admission := toolWaitBudgets(pagePictureTool, arguments{})
	if dispatch != pagepicturemodel.RequestBudget+10*time.Second || admission != pagepicturemodel.RequestBudget {
		t.Fatalf("picture dispatch=%s, admission=%s", dispatch, admission)
	}
	if remote.waitPool(pagePictureTool, admission, false) != remote.pagePictureSlots {
		t.Fatal("picture lost its dedicated pool")
	}
}
