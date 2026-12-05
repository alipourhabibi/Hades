package gitaly

import (
	"context"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/config"
	pb "gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
)

// RepositoryService wraps the Gitaly RepositoryService gRPC client.
type RepositoryService struct {
	client             pb.RepositoryServiceClient
	refClient          pb.RefServiceClient
	defaultStorageName string
}

func newRepositoryService(conn *grpc.ClientConn, c config.Gitaly) *RepositoryService {
	return &RepositoryService{
		client:             pb.NewRepositoryServiceClient(conn),
		refClient:          pb.NewRefServiceClient(conn),
		defaultStorageName: c.DefaultStorageName,
	}
}

// zeroOID is the object ID that means "no object". Repos here use SHA-1.
const zeroOID = "0000000000000000000000000000000000000000"

func (c *RepositoryService) pbRepo(repoPath string) *pb.Repository {
	return &pb.Repository{StorageName: c.defaultStorageName, RelativePath: repoPath, GlRepository: repoPath}
}

// CreateRef points ref at commit, but only if ref does not exist yet.
func (c *RepositoryService) CreateRef(ctx context.Context, repoPath, ref, commit string) error {
	_, err := c.client.WriteRef(ctx, &pb.WriteRefRequest{
		Repository:  c.pbRepo(repoPath),
		Ref:         []byte(ref),
		Revision:    []byte(commit),
		OldRevision: []byte(zeroOID),
	})
	return err
}

// DeleteRef removes ref.
func (c *RepositoryService) DeleteRef(ctx context.Context, repoPath, ref string) error {
	_, err := c.refClient.DeleteRefs(ctx, &pb.DeleteRefsRequest{
		Repository: c.pbRepo(repoPath),
		Refs:       [][]byte{[]byte(ref)},
	})
	return err
}

// DeleteRepository removes the Gitaly repository for the given module.
func (c *RepositoryService) DeleteRepository(ctx context.Context, in *registryv1.Module) error {
	_, err := c.client.RemoveRepository(ctx, &pb.RemoveRepositoryRequest{
		Repository: &pb.Repository{
			RelativePath: in.Name,
			StorageName:  c.defaultStorageName,
			GlRepository: in.Name,
		},
	})
	return err
}

// CreateRepository initialises a new bare Gitaly repository for the module.
func (c *RepositoryService) CreateRepository(ctx context.Context, in *registryv1.Module) error {
	if in.DefaultBranch == "" {
		in.DefaultBranch = "main"
	}
	_, err := c.client.CreateRepository(ctx, &pb.CreateRepositoryRequest{
		ObjectFormat:  pb.ObjectFormat_OBJECT_FORMAT_SHA1,
		DefaultBranch: []byte(in.DefaultBranch),
		Repository: &pb.Repository{
			RelativePath: in.Name,
			StorageName:  c.defaultStorageName,
			GlRepository: in.Name,
		},
	})
	return err
}
