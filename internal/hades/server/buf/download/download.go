// Package bufdownload implements the buf.build DownloadService protocol adapter.
// It translates buf.build wire types to internal types and delegates all
// business logic to the download.Handler.
package bufdownload

import (
	"context"
	"fmt"

	"buf.build/gen/go/bufbuild/registry/connectrpc/go/buf/registry/module/v1/modulev1connect"
	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	"connectrpc.com/connect"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/buf/dto"
	"github.com/alipourhabibi/Hades/internal/hades/server"
	"github.com/alipourhabibi/Hades/internal/hades/server/buf/bufref"
	"github.com/alipourhabibi/Hades/internal/hades/server/content"
	"github.com/alipourhabibi/Hades/utils/connerr"
	"github.com/alipourhabibi/Hades/utils/log"
)

type downloadProvider interface {
	Download(ctx context.Context, commitIDs []string, moduleRefs []*registryv1.ModuleRef) ([]*registryv1.DownloadResponseContent, error)
}

type Server struct {
	modulev1connect.UnimplementedDownloadServiceHandler

	handler downloadProvider
	refs    *bufref.Resolver
	logger  *log.LoggerWrapper
}

func NewServer(deps *server.Dependencies) *Server {
	return &Server{
		logger:  deps.Logger,
		handler: content.NewHandler(deps),
		refs:    bufref.NewFromDeps(deps),
	}
}

func (s *Server) Download(ctx context.Context, req *connect.Request[modulev1.DownloadRequest]) (*connect.Response[modulev1.DownloadResponse], error) {
	var commitIDs []string
	var moduleRefs []*registryv1.ModuleRef

	for _, v := range req.Msg.Values {
		t, err := s.refs.Resolve(ctx, v.GetResourceRef())
		if err != nil {
			return nil, err
		}
		if t.CommitID != "" {
			commitIDs = append(commitIDs, t.CommitID)
		} else {
			moduleRefs = append(moduleRefs, t.Module)
		}
	}

	contents, err := s.handler.Download(ctx, commitIDs, moduleRefs)
	if err != nil {
		return nil, err
	}

	// One content per requested value.
	//
	// Unlike GetCommits, buf does not read these by position: it keys them by
	// commit id. But it does fail with "no content returned for commit ID" when
	// one is missing, so a short response is still a protocol error, just a
	// clearer one than a mismatched pairing. Failing here names the request
	// element instead.
	if len(contents) != len(req.Msg.GetValues()) {
		return nil, connerr.NotFound(fmt.Sprintf(
			"asked for %d resources, found %d", len(req.Msg.GetValues()), len(contents)))
	}

	resp, err := dto.ToDownloadResponsePB(contents)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}
