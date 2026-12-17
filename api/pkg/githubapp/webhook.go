package githubapp

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	signaturePrefix = "sha256="
	branchRefPrefix = "refs/heads/"
)

// ValidSignature reports whether signature, the X-Hub-Signature-256 header of a webhook delivery,
// is the HMAC-SHA256 of body under secret.
func ValidSignature(secret, body []byte, signature string) bool {
	encoded, found := strings.CutPrefix(signature, signaturePrefix)
	if !found {
		return false
	}
	sent, err := hex.DecodeString(encoded)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(sent, mac.Sum(nil))
}

// Push is the part of a push event's payload that deploying it reads.
type Push struct {
	Ref     string `json:"ref"`
	After   string `json:"after"`
	Deleted bool   `json:"deleted"`
	// HeadCommit is nil for a deleted branch.
	HeadCommit *struct {
		Message string `json:"message"`
	} `json:"head_commit"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Sender struct {
		Login string `json:"login"`
	} `json:"sender"`
}

// Branch is the branch the push moved to a new commit; false for a tag or a deleted branch.
func (p Push) Branch() (string, bool) {
	if p.Deleted || p.HeadCommit == nil {
		return "", false
	}
	branch, found := strings.CutPrefix(p.Ref, branchRefPrefix)
	if !found {
		return "", false
	}
	return branch, branch != ""
}

// PullRequestEvent is the part of a pull_request event's payload that queuing its preview reads.
// The preview reads the pull request itself again from GitHub before it acts.
type PullRequestEvent struct {
	Action     string `json:"action"`
	Number     int32  `json:"number"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Sender struct {
		Login string `json:"login"`
	} `json:"sender"`
	Changes struct {
		Base *struct{} `json:"base"`
	} `json:"changes"`
}

// ChangesPreview reports whether the action can create, update or delete the pull request's
// preview: it opened, closed or reopened, its head moved, it left or entered draft, or it was
// retargeted to another base branch.
func (e PullRequestEvent) ChangesPreview() bool {
	switch e.Action {
	case "opened", "reopened", "synchronize", "closed", "ready_for_review", "converted_to_draft":
		return true
	case "edited":
		return e.Changes.Base != nil
	}
	return false
}
