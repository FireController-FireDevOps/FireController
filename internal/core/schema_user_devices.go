package core

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/sha256"
)

// A phone or computer that shows a user's new questions. principal_id is the
// login that added it: it gets nothing once that login loses access. Endpoint
// and keys come from the browser and only work with this instance's push key.
// See docs/job-questions.md.
const userDevicesTableSQL = `CREATE TABLE user_devices (
 id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(id),
 principal_id TEXT NOT NULL REFERENCES credentials(principal_id),
 endpoint TEXT NOT NULL UNIQUE,
 public_key TEXT NOT NULL,
 auth_secret TEXT NOT NULL,
 origin TEXT NOT NULL,
 silent INTEGER NOT NULL CHECK(silent IN(0,1)),
 failed_at TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL
)`

const userDevicesUserIndexSQL = `CREATE INDEX user_devices_user ON user_devices(user_id,created_at)`

// A notification still to send. The row goes when it is sent or given up.
const questionPushesTableSQL = `CREATE TABLE question_pushes (
 project_id TEXT NOT NULL,
 question_id TEXT NOT NULL,
 device_id TEXT NOT NULL REFERENCES user_devices(id) ON DELETE CASCADE,
 attempts INTEGER NOT NULL DEFAULT 0,
 due_at INTEGER NOT NULL,
 created_at INTEGER NOT NULL,
 PRIMARY KEY(project_id,question_id,device_id),
 FOREIGN KEY(project_id,question_id) REFERENCES job_questions(project_id,id) ON DELETE CASCADE
)`

const (
	questionPushesDueIndexSQL    = `CREATE INDEX question_pushes_due ON question_pushes(due_at)`
	questionPushesDeviceIndexSQL = `CREATE INDEX question_pushes_device ON question_pushes(device_id)`
)

// A reply notification still to send, one for each conversation and device, so
// replies that come close together make one. The row goes when it is sent, given
// up, or the conversation is deleted.
const replyPushesTableSQL = `CREATE TABLE reply_pushes (
 project_id TEXT NOT NULL,
 conversation_id TEXT NOT NULL,
 device_id TEXT NOT NULL REFERENCES user_devices(id) ON DELETE CASCADE,
 attempts INTEGER NOT NULL DEFAULT 0,
 due_at INTEGER NOT NULL,
 created_at INTEGER NOT NULL,
 PRIMARY KEY(project_id,conversation_id,device_id),
 FOREIGN KEY(project_id,conversation_id) REFERENCES page_question_people(project_id,conversation_id) ON DELETE CASCADE
)`

const (
	replyPushesDueIndexSQL    = `CREATE INDEX reply_pushes_due ON reply_pushes(due_at)`
	replyPushesDeviceIndexSQL = `CREATE INDEX reply_pushes_device ON reply_pushes(device_id)`
)

// ReplyPushesStep upgrades jobs v26 to v27. Remove it after it is live.
var ReplyPushesStep = []string{replyPushesTableSQL, replyPushesDueIndexSQL, replyPushesDeviceIndexSQL}

// PushKey is the key this instance signs browser notifications with. It is
// derived from the instance's signing key, so it is never stored by itself.
func (s *Store) PushKey() (*ecdsa.PrivateKey, error) {
	mac := hmac.New(sha256.New, s.signingKey)
	_, _ = mac.Write([]byte("firecontroller/browser-push/v1"))
	return ecdsa.ParseRawPrivateKey(elliptic.P256(), mac.Sum(nil))
}
