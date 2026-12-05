// Package bufid encodes ids on the buf.registry boundary.
//
// buf marks its id fields with the protovalidate rule string.tuuid, which means
// 32 hex characters and no hyphens. Hades uses the hyphenated form everywhere
// else, so every id crossing into a buf.registry message has to be converted.
//
// The conversion lives here and is called from internal/buf/dto, which is the
// only place buf messages are built. Doing it field by field in several places
// is what produced E2E-036: the rule was applied to Commit.Id and to none of
// the other six ids on the same two messages.
package bufid

import (
	"errors"

	"github.com/alipourhabibi/Hades/internal/hades/storage/db/sqlutil"
)

// ErrNotAnID is returned when a value that has to be an id is not one in
// either spelling.
//
// It is a plain sentinel. The caller in internal/buf/dto turns it into a
// connect error, because that is the layer that owns the boundary. A bad id
// here means our own stored data is wrong, not that the client sent something
// bad, so it becomes Internal and not InvalidArgument.
var ErrNotAnID = errors.New("bufid: value is not a uuid")

// Trim returns the id in the form buf wants: 32 hex characters, no hyphens.
//
// Anything that is not a canonical hyphenated UUID comes back unchanged. That
// is deliberate. An empty created_by_user_id stays empty, and a malformed value
// is left for protovalidate to reject rather than rewritten into something that
// looks valid.
func Trim(id string) string {
	return sqlutil.ID(id)
}

// Expand returns the id in the hyphenated form the rest of Hades uses.
//
// Nothing on the request path needs this today: every id column on the buf path
// is a PostgreSQL UUID, whose input accepts the dashless spelling, and every
// SQLite query already normalises through sqlutil. It is here so a caller that
// does need the canonical form has one name to reach for instead of a second
// implementation.
func Expand(id string) string {
	return sqlutil.Canonical(id)
}

// TrimRequired is Trim for a field buf marks required.
//
// It returns ErrNotAnID when the value is not an id, instead of passing it
// through. ToCommitPB used to do uuid.Parse and drop the error, so a bad id
// became the zero UUID: 32 zeroes, which is a valid trimmed UUID and therefore
// passes every check after it. Failing here is the difference between a visible
// error and a commit that quietly claims to belong to module 000...0.
func TrimRequired(id string) (string, error) {
	trimmed := Trim(id)
	if !isTrimmed(trimmed) {
		return "", ErrNotAnID
	}
	return trimmed, nil
}

// TrimOptional is TrimRequired for a field buf allows to be empty, such as
// Commit.created_by_user_id, which is empty when the user is gone.
func TrimOptional(id string) (string, error) {
	if id == "" {
		return "", nil
	}
	return TrimRequired(id)
}

// isTrimmed reports whether s is what buf's string.tuuid rule accepts:
// exactly 32 hex characters.
func isTrimmed(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < 32; i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
