// Package dto converts between Hades types and the buf.build registry wire
// types.
//
// This package is the only place a buf message is built, replies included.
// TestBufMessagesAreBuiltOnlyInDTO fails the build when one is built anywhere
// else. Two rules hold here and nowhere else:
//
//  1. Every buf.registry id goes through bufid. Never assign an id straight
//     across. The buf protocol wants 32 hex characters and Hades uses the
//     hyphenated form. Once the rule was applied to one field out of seven,
//     and buf rejected the other six.
//  2. exhaustruct is enabled for this package in .golangci.yml. A buf message
//     that gains a field fails the build here until someone writes a line for
//     it, rather than going out as a zero value.
package dto

import (
	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/buf/bufid"
	"github.com/alipourhabibi/Hades/utils/connerr"
)

// ToGetModulesResponsePB builds the GetModules reply, in the order given.
func ToGetModulesResponsePB(in []*registryv1.Module) (*modulev1.GetModulesResponse, error) {
	modules := make([]*modulev1.Module, 0, len(in))
	for _, mod := range in {
		m, err := ToBufModulePB(mod)
		if err != nil {
			return nil, err
		}
		modules = append(modules, m)
	}
	return &modulev1.GetModulesResponse{Modules: modules}, nil
}

// ToBufModulePB converts an internal Module to the buf.build wire type.
func ToBufModulePB(in *registryv1.Module) (*modulev1.Module, error) {
	id, err := bufid.TrimRequired(in.GetId())
	if err != nil {
		return nil, connerr.InternalCause("module id is not a uuid: "+in.GetId(), err)
	}
	ownerID, err := bufid.TrimRequired(in.GetOwnerId())
	if err != nil {
		return nil, connerr.InternalCause("module owner id is not a uuid: "+in.GetOwnerId(), err)
	}

	return &modulev1.Module{
		Id:         id,
		CreateTime: in.GetCreateTime(),
		UpdateTime: in.GetUpdateTime(),
		// Already the module alone, since the column was split. buf wants it
		// that way and carries the owner separately, through
		// ModuleRef.Name.owner and OwnerService.
		Name:             in.GetName(),
		OwnerId:          ownerID,
		Visibility:       modulev1.ModuleVisibility(in.GetVisibility()),
		State:            modulev1.ModuleState(in.GetState()),
		Description:      in.GetDescription(),
		Url:              in.GetUrl(),
		DefaultLabelName: in.GetDefaultLabelName(),
	}, nil
}

// FromModuleRefPB converts a buf.build ModuleRef to the internal type.
//
// The id is not converted. Storage normalises it: every id column on this path
// is a PostgreSQL UUID, whose input takes the dashless spelling, and every
// SQLite query goes through sqlutil. Converting again here would be a second
// implementation of a rule that already holds.
// The three fields are mutually exclusive in practice: a ref is either an id or
// an owner and a module name. registryv1.ModuleRef is a flat struct rather than
// a oneof, so the unused side is written out as empty here to say so.
func FromModuleRefPB(in *modulev1.ModuleRef) *registryv1.ModuleRef {
	if in == nil {
		return &registryv1.ModuleRef{Id: "", Owner: "", Module: ""}
	}
	if in.GetId() != "" {
		return &registryv1.ModuleRef{Id: in.GetId(), Owner: "", Module: ""}
	}
	return &registryv1.ModuleRef{
		Id:     "",
		Owner:  in.GetName().GetOwner(),
		Module: in.GetName().GetModule(),
	}
}
