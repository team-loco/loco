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
