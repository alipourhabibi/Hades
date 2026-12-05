// Package bufowner implements the buf.registry.owner.v1 OwnerService protocol
// adapter.
//
// buf calls it to turn an owner id into an owner name. A commit carries
// owner_id, and the client needs the name to build the module's full name, so
// without this service a dependency on another owner's module cannot resolve
// and buf reports the registry as too old to talk to.
package bufowner

import (
	"context"

	"buf.build/gen/go/bufbuild/registry/connectrpc/go/buf/registry/owner/v1/ownerv1connect"
	ownerv1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/owner/v1"
	"connectrpc.com/connect"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/internal/buf/dto"
	"github.com/alipourhabibi/Hades/internal/hades/server"
	"github.com/alipourhabibi/Hades/utils/connerr"
	"github.com/alipourhabibi/Hades/utils/log"
)

// ownerLookup is the subset of user storage this adapter needs.
//
// One interface for both arms of buf's oneof, because an organisation is a user
// row with a different type.
type ownerLookup interface {
	GetByID(ctx context.Context, id string) (*identityv1.User, error)
	GetByUsername(ctx context.Context, username string) (*identityv1.User, error)
}

// Server is the buf.build protocol adapter for owner lookups.
type Server struct {
	ownerv1connect.UnimplementedOwnerServiceHandler

	users  ownerLookup
	logger *log.LoggerWrapper
}

func NewServer(deps *server.Dependencies) *Server {
	return &Server{
		logger: deps.Logger,
		users:  deps.UserDB,
	}
}

// GetOwners returns one Owner per ref, in request order.
//
// Order and count both matter: buf checks that it got as many owners as it
// asked for and then reads them by position.
func (s *Server) GetOwners(
	ctx context.Context,
	req *connect.Request[ownerv1.GetOwnersRequest],
) (*connect.Response[ownerv1.GetOwnersResponse], error) {
	refs := req.Msg.GetOwnerRefs()
	owners := make([]*ownerv1.Owner, 0, len(refs))

	for _, ref := range refs {
		account, err := s.lookup(ctx, ref)
		if err != nil {
			return nil, err
		}
		owner, err := dto.ToBufOwnerPB(account)
		if err != nil {
			return nil, err
		}
		owners = append(owners, owner)
	}

	return connect.NewResponse(&ownerv1.GetOwnersResponse{Owners: owners}), nil
}

// lookup resolves one ref, by id or by name.
//
// The id is passed through as it arrives. Storage normalises it: the column is
// a PostgreSQL UUID, whose input takes the dashless spelling buf sends, and the
// SQLite queries go through sqlutil.
func (s *Server) lookup(ctx context.Context, ref *ownerv1.OwnerRef) (*identityv1.User, error) {
	var (
		account *identityv1.User
		err     error
	)
	switch {
	case ref.GetId() != "":
		account, err = s.users.GetByID(ctx, ref.GetId())
	case ref.GetName() != "":
		account, err = s.users.GetByUsername(ctx, ref.GetName())
	default:
		return nil, connerr.InvalidArgument("owner ref carries neither an id nor a name")
	}
	if err != nil {
		// User storage returns the driver's no-rows error unchanged, on both
		// backends, and FromDB is what turns it into NotFound. An owner that
		// does not exist is an ordinary answer, so it is not logged as a
		// failure; anything else is.
		cerr := connerr.FromDB(err)
		if connect.CodeOf(cerr) != connect.CodeNotFound {
			s.logger.Error("failed to resolve an owner", "error", err, "procedure", "GetOwners")
		}
		return nil, cerr
	}
	return account, nil
}
