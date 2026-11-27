package mockplatform_test

import (
	"testing"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/testenv"
)

const (
	riverside = "dev-riverside-coordinator"
	viewer    = "dev-riverside-viewer"
	hillview  = "dev-hillview-coordinator"
)

func TestRecordsAreScopedToTheClinic(t *testing.T) {
	env := testenv.Start(t)
	for _, path := range []string{"/v1/referrals/rf-101", "/v1/referrals/rf-101/documents", "/v1/patients/pt-101"} {
		if status := testenv.Request(t, env.Platform.URL, path, riverside, "", nil, nil); status != 200 {
			t.Errorf("own clinic %s: %d", path, status)
		}
		if status := testenv.Request(t, env.Platform.URL, path, hillview, "", nil, nil); status != 404 {
			t.Errorf("other clinic %s: %d, want 404", path, status)
		}
		if status := testenv.Request(t, env.Platform.URL, path, "unknown", "", nil, nil); status != 401 {
			t.Errorf("unknown credential %s: %d, want 401", path, status)
		}
	}
}

func TestReferralsArePaged(t *testing.T) {
	client := testenv.Start(t).Client(t, riverside)
	var cursor *string
	total, pages := 0, 0
	for {
		page, err := client.Referrals(cursor)
		if err != nil {
			t.Fatal(err)
		}
		total, pages = total+len(page.Items), pages+1
		if cursor = page.NextCursor; cursor == nil {
			break
		}
	}
	if total != 10 || pages != 3 {
		t.Fatalf("%d referrals on %d pages", total, pages)
	}
}

func TestALostResponseIsRecoveredByRepeatingTheOperation(t *testing.T) {
	client := testenv.Start(t).Client(t, riverside)
	input := model.TaskInput{ReferralID: "rf-106", Title: "Call", Note: "Confirm the date."}

	if _, err := client.CreateTask("key-00000001", input); model.Status(err) != 504 {
		t.Fatalf("first attempt: %v, want 504", err)
	}
	retry, err := client.CreateTask("key-00000001", input)
	if err != nil || !retry.Replayed {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	input.Title = "Something else"
	if _, err := client.CreateTask("key-00000001", input); model.Status(err) != 409 {
		t.Fatalf("changed content: %v, want 409", err)
	}
	if tasks, err := client.Tasks(); err != nil || len(tasks) != 1 {
		t.Fatalf("tasks: %v %v", tasks, err)
	}
}

func TestViewersCannotCreateTasks(t *testing.T) {
	client := testenv.Start(t).Client(t, viewer)
	_, err := client.CreateTask("key-00000001", model.TaskInput{ReferralID: "rf-101", Title: "t", Note: "n"})
	if model.Status(err) != 403 {
		t.Fatalf("got %v, want 403", err)
	}
}
