// Package hades wires all service handlers into an HTTP server and
// manages the server lifecycle.
package hades

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/internal/goproxy"
	authorizationengine "github.com/alipourhabibi/Hades/internal/hades/authorization"
	"github.com/alipourhabibi/Hades/internal/hades/cache"
	"github.com/alipourhabibi/Hades/internal/hades/server"
	authsvc "github.com/alipourhabibi/Hades/internal/hades/server/auth"
	"github.com/alipourhabibi/Hades/internal/hades/server/authorization"
	"github.com/alipourhabibi/Hades/internal/hades/server/buf/authn"
	bufcommits "github.com/alipourhabibi/Hades/internal/hades/server/buf/commits"
	"github.com/alipourhabibi/Hades/internal/hades/server/buf/download"
	"github.com/alipourhabibi/Hades/internal/hades/server/buf/graph"
	bufmodules "github.com/alipourhabibi/Hades/internal/hades/server/buf/modules"
	"github.com/alipourhabibi/Hades/internal/hades/server/buf/owner"
	"github.com/alipourhabibi/Hades/internal/hades/server/buf/upload"
	"github.com/alipourhabibi/Hades/internal/hades/server/buf/user"
	commitsvc "github.com/alipourhabibi/Hades/internal/hades/server/commit"
	contentsvc "github.com/alipourhabibi/Hades/internal/hades/server/content"
	identitysvc "github.com/alipourhabibi/Hades/internal/hades/server/identity"
	metasvc "github.com/alipourhabibi/Hades/internal/hades/server/meta"
	"github.com/alipourhabibi/Hades/internal/hades/server/module"
	notificationsvc "github.com/alipourhabibi/Hades/internal/hades/server/notification"
	"github.com/alipourhabibi/Hades/internal/hades/sessioncache"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db"
	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
	"github.com/alipourhabibi/Hades/internal/hades/storage/git/gitfactory"
	"github.com/alipourhabibi/Hades/internal/proto/breaking"
	"github.com/alipourhabibi/Hades/internal/proto/lint"
	sdkstorage "github.com/alipourhabibi/Hades/internal/sdk/storage"
	"github.com/alipourhabibi/Hades/internal/sdk/storagefactory"
	"github.com/alipourhabibi/Hades/utils/clientip"
	emailutils "github.com/alipourhabibi/Hades/utils/email"
	"github.com/alipourhabibi/Hades/utils/log"
)

// SchemaRegistryServer is the top-level server. Constructed by NewServer; started by Run.
type SchemaRegistryServer struct {
	logger     *log.LoggerWrapper
	db         db.Store
	gitStorage git.Storage
	config     *config.Config
	serverSet  *SchemaRegistryServerSet
	listenPort int
	certFile   string
	keyFile    string
}

// SchemaRegistryServerSet holds all Connect-RPC service handlers.
type SchemaRegistryServerSet struct {
	AuthServer          *authsvc.Server
	AuthorizationServer *authorization.Server
	ModuleServer        *module.Server
	CommitHandler       *commitsvc.Handler
	ContentHandler      *contentsvc.Handler
	MetaHandler         *metasvc.Handler
	IdentityHandler     *identitysvc.Handler
	NotifHandler        *notificationsvc.Handler
	BufModuleServer     *bufmodules.Server
	BufCommitServer     *bufcommits.Server
	BufUploadServer     *bufupload.Server
	BufGraphServer      *bufgraph.Server
	BufDownloadServer   *bufdownload.Server
	BufOwnerServer      *bufowner.Server
	BufUserServer       *bufuser.Server
	BufAlphaAuthnServer *bufauthn.Server
	GoProxyHandler      *goproxy.Handler
	SDKBackend          sdkstorage.Backend
}

// NewServer constructs a fully wired SchemaRegistryServer from config.
func NewServer(ctx context.Context, c *config.Config) (*SchemaRegistryServer, error) {
	logger, err := newLogger(c.Logger)
	if err != nil {
		return nil, fmt.Errorf("server: logger: %w", err)
	}

	dbBackend, err := db.NewFromConfig(*c, logger)
	if err != nil {
		return nil, fmt.Errorf("server: db: %w", err)
	}

	gitStorage, err := gitfactory.NewFromConfig(c)
	if err != nil {
		return nil, fmt.Errorf("server: git: %w", err)
	}

	// Fail here rather than on every request. A git root that does not hold the
	// repositories the database knows about breaks every read and every push,
	// deep inside a handler, with the cause masked at the RPC boundary.
	if err := verifyGitStorage(ctx, logger, dbBackend.Module(), gitStorage); err != nil {
		return nil, fmt.Errorf("server: git storage: %w", err)
	}

	ss := &SchemaRegistryServer{
		listenPort: 50051,
		config:     c,
		certFile:   c.Server.CertFile,
		keyFile:    c.Server.CertKey,
		logger:     logger,
		db:         dbBackend,
		gitStorage: gitStorage,
	}
	if c.Server.ListenPort != 0 {
		ss.listenPort = c.Server.ListenPort
	}

	cacheBackend, err := cache.New(c.Backends, c.Redis)
	if err != nil {
		return nil, fmt.Errorf("server: cache: %w", err)
	}

	opaTTL := c.OPA.BindingCacheTTL
	if opaTTL == 0 {
		if c.Backends.Cache == config.CacheRedis {
			opaTTL = 60 * time.Second
		} else {
			opaTTL = 10 * time.Second
		}
	}
	opaEngine, err := authorizationengine.New(ctx, ss.db.OPABinding(), cacheBackend, opaTTL,
		authorizationengine.WithSuperAdmins(c.OPA.SuperAdmins),
		authorizationengine.WithLogger(ss.logger),
	)
	if err != nil {
		return nil, fmt.Errorf("server: opa engine: %w", err)
	}

	// The session cache is on only where a revoke reaches every process.
	sessions, users := ss.db.Session(), ss.db.User()
	if sessioncache.Enabled(c.Backends.Cache == config.CacheRedis, c.Backends.Database != config.DatabasePostgres) {
		ws, wu := sessioncache.Wrap(sessions, users, cacheBackend, ss.logger)
		sessions, users = ws, wu
	}

	authorizationServer := authorization.NewServer(ss.logger, users, sessions, opaEngine)
	authorizationServer.
		WithAPITokenStorage(ss.db.APIToken()).
		WithTOTPSecretStorage(ss.db.TOTPSecret()).
		WithCache(cacheBackend)

	// Refuse to start with a half-wired authorization server. Every dependency
	// it takes is optional at the type level, and a missing one used to turn a
	// security control into a silent no-op rather than an error.
	if err := authorizationServer.Validate(); err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}

	sdkBackend, err := storagefactory.New(*c, ss.gitStorage)
	if err != nil {
		return nil, fmt.Errorf("server: sdk artifact storage: %w", err)
	}

	trustedProxies, err := clientip.ParseTrustedProxies(c.Server.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("server: server.trustedProxies: %w", err)
	}

	deps := &server.Dependencies{
		TrustedProxies:      trustedProxies,
		Logger:              ss.logger,
		OPAEngine:           opaEngine,
		Authorization:       authorizationServer,
		ModuleDB:            ss.db.Module(),
		CommitDB:            ss.db.Commit(),
		ResourceDB:          ss.db.Resource(),
		CommitDepDB:         ss.db.CommitDep(),
		SDKJobDB:            ss.db.SDKJob(),
		SDKStorageBackend:   sdkBackend,
		OrgDB:               ss.db.Org(),
		CIRunDB:             ss.db.CIRun(),
		NotificationDB:      ss.db.Notification(),
		GitStorage:          ss.gitStorage,
		GitalyOpLog:         ss.db.GitalyOpLog(),
		UserDB:              users,
		SessionDB:           sessions,
		UoW:                 ss.db,
		SDKConfig:           c.SDK,
		ProtoLinter:         lint.New(c.SDK.BufBin),
		BreakingChk:         breaking.New(c.SDK.BufBin),
		EmailVerificationDB: ss.db.EmailVerification(),
		PasswordResetDB:     ss.db.PasswordReset(),
		OAuthIdentityDB:     ss.db.OAuthIdentity(),
		APITokenDB:          ss.db.APIToken(),
		DeviceGrantDB:       ss.db.DeviceGrant(),
		TOTPSecretDB:        ss.db.TOTPSecret(),
		BackupCodeDB:        ss.db.BackupCode(),
		AuditLogDB:          ss.db.AuditLog(),
		Cache:               cacheBackend,
		EmailSender:         emailutils.New(c.Email, ss.logger),
		AuthConfig:          c.Auth,
		TOTPConfig:          c.TOTP,
		OAuthConfig:         c.OAuth,
		RegistryHost:        c.Server.RegistryHost,
		ReservedOwnerNames:  c.Server.ReservedOwnerNames,
		SuperAdmins:         c.OPA.SuperAdmins,
	}

	ss.serverSet = &SchemaRegistryServerSet{
		AuthorizationServer: authorizationServer,
		AuthServer:          authsvc.NewServer(deps),
		ModuleServer:        module.NewServer(deps),
		CommitHandler:       commitsvc.NewHandler(deps),
		ContentHandler:      contentsvc.NewHandler(deps),
		MetaHandler:         metasvc.NewHandler(deps),
		IdentityHandler:     identitysvc.NewHandler(deps),
		NotifHandler:        notificationsvc.NewHandler(deps),
		BufModuleServer:     bufmodules.NewServer(deps),
		BufCommitServer:     bufcommits.NewServer(deps),
		BufUploadServer:     bufupload.NewServer(deps),
		BufGraphServer:      bufgraph.NewServer(deps),
		BufDownloadServer:   bufdownload.NewServer(deps),
		BufOwnerServer:      bufowner.NewServer(deps),
		BufUserServer:       bufuser.NewServer(deps),
		BufAlphaAuthnServer: bufauthn.NewServer(deps),
		GoProxyHandler:      goproxy.NewHandler(deps, c.Server.RegistryHost),
		SDKBackend:          sdkBackend,
	}

	return ss, nil
}

// Close releases the resources the server owns. It is called once, after Run
// has returned, so the git connections are closed and the logger's buffered
// writes are flushed rather than lost on exit.
func (s *SchemaRegistryServer) Close() error {
	var errs []error
	if s.gitStorage != nil {
		if err := s.gitStorage.Close(); err != nil {
			errs = append(errs, fmt.Errorf("git storage: %w", err))
		}
	}
	// The logger closes last: everything above may want to log.
	if s.logger != nil {
		if err := s.logger.Close(); err != nil {
			errs = append(errs, fmt.Errorf("logger: %w", err))
		}
	}
	return errors.Join(errs...)
}

// newLogger constructs a logger from config.
func newLogger(c config.Logger) (*log.LoggerWrapper, error) {
	switch c.Engine {
	case log.Zap:
		return log.NewZapWithConfig(c)
	default:
		return log.NewWithConfig(c)
	}
}
