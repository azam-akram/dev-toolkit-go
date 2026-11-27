package mockplatform

import (
	"crypto/rand"
	"net/http"
	"strings"
	"sync"
	"time"

	"dev-toolkit-go/referral-workbench/internal/model"
)

// operation identifies one task creation. Keys are private to the user who sent them.
type operation struct {
	clinicID, userID, key string
}

type entry struct {
	clinicID string
	task     model.Task
}

// taskLog stores tasks in memory. It is safe for concurrent use; the zero value is ready.
type taskLog struct {
	mu          sync.Mutex
	entries     []entry
	byOperation map[operation]int // index into entries
}

// create stores a task once per operation. Repeating an operation with the same content returns the stored task
// marked as replayed; repeating it with different content is a conflict.
func (l *taskLog) create(session model.Session, key string, input model.TaskInput) (model.TaskResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	op := operation{session.ClinicID, session.UserID, key}
	if i, seen := l.byOperation[op]; seen {
		stored := l.entries[i].task
		if stored.TaskInput != input {
			return model.TaskResult{}, model.Fail(http.StatusConflict, "operation_conflict", "This idempotency key was already used for a different task.")
		}
		return model.TaskResult{Task: stored, Replayed: true}, nil
	}

	task := model.Task{
		TaskInput: input,
		ID:        "task-" + strings.ToLower(rand.Text()),
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		CreatedBy: session.UserID,
	}
	if l.byOperation == nil {
		l.byOperation = map[operation]int{}
	}
	l.byOperation[op] = len(l.entries)
	l.entries = append(l.entries, entry{session.ClinicID, task})
	return model.TaskResult{Task: task}, nil
}

// list returns a clinic's tasks, oldest first.
func (l *taskLog) list(clinicID string) []model.Task {
	l.mu.Lock()
	defer l.mu.Unlock()

	tasks := []model.Task{}
	for _, e := range l.entries {
		if e.clinicID == clinicID {
			tasks = append(tasks, e.task)
		}
	}
	return tasks
}
