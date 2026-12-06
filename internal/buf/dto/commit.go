package dto

import (
	"fmt"

	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/buf/bufid"
	"github.com/alipourhabibi/Hades/utils/connerr"
)

// ToCommitPB converts an internal Commit to the buf.build wire type.
//
// Every id goes through bufid. All four of them: Commit.id used to be the only
// one converted, and the other three went out hyphenated.
func ToCommitPB(in *registryv1.Commit) (*modulev1.Commit, error) {
	id, err := bufid.TrimRequired(in.GetId())
	if err != nil {
		return nil, connerr.InternalCause("commit id is not a uuid: "+in.GetId(), err)
	}
	ownerID, err := bufid.TrimRequired(in.GetOwnerId())
	if err != nil {
		return nil, connerr.InternalCause("commit owner id is not a uuid: "+in.GetOwnerId(), err)
	}
	moduleID, err := bufid.TrimRequired(in.GetModuleId())
	if err != nil {
		return nil, connerr.InternalCause("commit module id is not a uuid: "+in.GetModuleId(), err)
	}
	// Optional on purpose. buf allows this one to be empty, for a commit whose
	// author is gone.
	createdBy, err := bufid.TrimOptional(in.GetCreatedByUserId())
	if err != nil {
		return nil, connerr.InternalCause("commit author id is not a uuid: "+in.GetCreatedByUserId(), err)
	}
	digest, err := toDigestPB(in.GetDigest())
	if err != nil {
		return nil, err
	}

	return &modulev1.Commit{
		Id:               id,
		CreateTime:       in.GetCreateTime(),
		OwnerId:          ownerID,
		ModuleId:         moduleID,
		Digest:           digest,
		CreatedByUserId:  createdBy,
		SourceControlUrl: in.GetSourceControlUrl(),
	}, nil
}

// CommitRef is one GetCommits resource ref, as buf sent it. Exactly one field
// is set. The ids may be hyphenated or not.
type CommitRef struct {
	CommitID   string
	ModuleID   string
	ModuleName string // owner/name
}

// ToGetCommitsResponsePB pairs each ref with its commit from found and builds
// the reply, in request order.
//
// Order and count are part of the contract. buf checks it got one commit per
// ref and then reads them by position. So a ref with no commit is NotFound,
// never a shorter list: a short list that happened to line up would pair a
// commit with the wrong ref.
func ToGetCommitsResponsePB(refs []CommitRef, found []*registryv1.Commit) (*modulev1.GetCommitsResponse, error) {
	byCommitID := make(map[string]*registryv1.Commit, len(found))
	byModuleID := make(map[string]*registryv1.Commit, len(found))
	byModuleName := make(map[string]*registryv1.Commit, len(found))
	for _, c := range found {
		byCommitID[bufid.Trim(c.GetId())] = c
		byModuleID[bufid.Trim(c.GetModuleId())] = c
		if m := c.GetModule(); m.GetName() != "" {
			byModuleName[m.GetOwnerName()+"/"+m.GetName()] = c
		}
	}

	ordered := make([]*registryv1.Commit, 0, len(refs))
	for i, r := range refs {
		var c *registryv1.Commit
		switch {
		case r.CommitID != "":
			c = byCommitID[bufid.Trim(r.CommitID)]
		case r.ModuleID != "":
			c = byModuleID[bufid.Trim(r.ModuleID)]
		default:
			c = byModuleName[r.ModuleName]
		}
		if c == nil {
			return nil, connerr.NotFound(fmt.Sprintf("no commit for resource_refs[%d]", i))
		}
		ordered = append(ordered, c)
	}

	commits, err := toCommitsPB(ordered)
	if err != nil {
		return nil, err
	}
	return &modulev1.GetCommitsResponse{Commits: commits}, nil
}

// toCommitsPB converts a list of commits, keeping the order.
func toCommitsPB(in []*registryv1.Commit) ([]*modulev1.Commit, error) {
	out := make([]*modulev1.Commit, 0, len(in))
	for _, c := range in {
		cmt, err := ToCommitPB(c)
		if err != nil {
			return nil, err
		}
		out = append(out, cmt)
	}
	return out, nil
}

// b5DigestLen is the length of a b5 digest in bytes. A hex rendering of one is
// 128 characters, and buf rejects that with "expected 64 bytes, got 128".
const b5DigestLen = 64

// toDigestPB converts a stored digest to the buf wire type.
//
// registryv1.Digest.Value already holds the raw bytes. The column is hex text
// and every storage scanner runs it through commit.DecodeDigest, and the upload
// handler builds the bytes directly. This used to hex-decode again and fall
// back to the raw value when that failed, which is why nobody noticed: the
// fallback was doing all the work, and the decode would have quietly halved any
// digest whose bytes happened to be valid hex.
//
// buf marks Digest.type, Digest.value and Commit.digest all required, so a
// commit with no digest cannot go on this wire at all. A module that has never
// been pushed to has exactly that: the commit CreateModuleByName seeds holds the
// README and carries no digest.
//
// That case is NotFound, not Internal. GetCommitsResponse.commits is declared
// with min_items 1, so "this module has no commits" cannot be expressed as an
// empty list and the registry has to answer with an error. NotFound is the one
// buf is built for: it wraps every GetCommits failure through
// maybeNewNotFoundError and turns that code into a clean "not found" for the
// user, where Internal surfaces as a server fault.
func toDigestPB(in *registryv1.Digest) (*modulev1.Digest, error) {
	if in == nil || len(in.GetValue()) == 0 {
		return nil, connerr.NotFound("module has no pushed commits")
	}
	if in.GetType() == registryv1.DigestType_DIGEST_TYPE_UNSPECIFIED {
		return nil, connerr.Internal("commit digest has no type")
	}
	if in.GetType() == registryv1.DigestType_DIGEST_TYPE_B5 && len(in.GetValue()) != b5DigestLen {
		return nil, connerr.Internal(fmt.Sprintf(
			"b5 digest is %d bytes, want %d", len(in.GetValue()), b5DigestLen))
	}
	return &modulev1.Digest{
		Type:  modulev1.DigestType(in.GetType()),
		Value: in.GetValue(),
	}, nil
}
