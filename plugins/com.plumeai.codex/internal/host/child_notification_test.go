// child_notification_test.go 验证子线程 thread/started、item/*、turn/completed 与 thread/closed 回流到根订阅 OnChildNotification。
package host

import (
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

func TestChildThreadNotificationsRouteToRootOnChildNotification(t *testing.T) {
	h := New(Options{Spawn: newMockHostSpawner().Spawn, DisableIdleTimeout: true})
	defer h.Shutdown("test_done")
	var got []string
	var fileChanges []string
	unsub := h.SubscribeThread("root-1", protocol.ThreadSubscriptionHandlers{
		OnChildNotification: func(childID, method string, _ map[string]any) {
			got = append(got, childID+":"+method)
		},
		OnChildFileChange: func(method string, _ map[string]any) {
			fileChanges = append(fileChanges, method)
		},
	})
	defer unsub()

	h.routeNotification("thread/started", map[string]any{
		"thread": map[string]any{
			"id":     "child-1",
			"source": map[string]any{"subAgent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": "root-1"}}},
		},
	})
	h.routeNotification("turn/started", map[string]any{"threadId": "child-1", "turn": map[string]any{"id": "ct-1"}})
	h.routeNotification("item/started", map[string]any{
		"threadId": "child-1",
		"item":     map[string]any{"id": "fc-1", "type": "fileChange"},
	})
	h.routeNotification("turn/completed", map[string]any{"threadId": "child-1", "turn": map[string]any{"id": "ct-1", "status": "completed"}})
	h.routeNotification(protocol.MethodThreadClosed, map[string]any{"threadId": "child-1"})

	want := []string{
		"child-1:thread/started",
		"child-1:turn/started",
		"child-1:item/started",
		"child-1:turn/completed",
		"child-1:thread/closed",
	}
	if len(got) != len(want) {
		t.Fatalf("unexpected child notifications: got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("notification[%d] = %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
	if len(fileChanges) != 1 || fileChanges[0] != "item/started" {
		t.Fatalf("expected OnChildFileChange preserved alongside OnChildNotification, got %v", fileChanges)
	}
}
