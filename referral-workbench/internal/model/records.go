// Package model defines the records the workbench exchanges with the platform, and the error type shared by
// every layer.
package model

// Session identifies the user behind a credential: who they are, which clinic they belong to and their role.
type Session struct {
	UserID     string `json:"userId"`
	ClinicID   string `json:"clinicId"`
	ClinicName string `json:"clinicName"`
	Role       string `json:"role"`
}

// Referral is a request for a specialist to see a patient.
type Referral struct {
	ID         string `json:"id"`
	PatientID  string `json:"patientId"`
	Specialty  string `json:"specialty"`
	ReceivedAt string `json:"receivedAt"` // RFC 3339
	Reason     string `json:"reason"`     // empty when none was recorded
}

// ReferralPage is one page of a clinic's referrals. NextCursor is nil on the last page.
type ReferralPage struct {
	Items      []Referral `json:"items"`
	NextCursor *string    `json:"nextCursor"`
}

// Patient holds the patient details the workbench shows. Phone is nil when no number is on file.
type Patient struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	DateOfBirth string  `json:"dateOfBirth"` // YYYY-MM-DD
	Phone       *string `json:"phone"`
}

// Document is a supporting letter. It belongs to one patient and one referral.
type Document struct {
	ID         string `json:"id"`
	PatientID  string `json:"patientId"`
	ReferralID string `json:"referralId"`
	Title      string `json:"title"`
	Text       string `json:"text"`
}

// TaskInput is the content of a follow-up task to be created.
type TaskInput struct {
	ReferralID string `json:"referralId"`
	Title      string `json:"title"`
	Note       string `json:"note"`
}

// Task is a follow-up task the platform has stored.
type Task struct {
	TaskInput
	ID        string `json:"id"`
	CreatedAt string `json:"createdAt"`
	CreatedBy string `json:"createdBy"`
}

// TaskResult is the platform's receipt for a task. Replayed is true when the task already existed for the same
// idempotency key.
type TaskResult struct {
	Task     Task `json:"task"`
	Replayed bool `json:"replayed"`
}
