package v1

import (
	"context"
	"log/slog"

	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/blobstore"
	"github.com/TheSlopMachine/llm-router/internal/services/budgets"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
	"github.com/TheSlopMachine/llm-router/internal/services/token"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

// Params carries every dependency of the v1 Handler in one value,
// so adding a service touches one struct instead of every call site.
type Params struct {
	Tokens        *token.GormService
	RouterSvc     *router.Service
	AccountingSvc *accounting.Service
	// BudgetsSvc blocks router tokens whose budget is spent. Nil blocks none.
	BudgetsSvc     *budgets.Service
	ProviderSvc    *provider.GormService
	ModelInfoSvc   *modelinfo.GormService
	VirtualSvc     *virtual.GormService
	BlobStore      *blobstore.Store
	MaxUploadBytes func(ctx context.Context) (int64, error)
	Logger         *slog.Logger
}

// New constructs a v1 Handler.
func New(parameters Params) *Handler {
	return &Handler{
		tokens:         parameters.Tokens,
		router:         parameters.RouterSvc,
		accounting:     parameters.AccountingSvc,
		budgets:        parameters.BudgetsSvc,
		providerSvc:    parameters.ProviderSvc,
		modelInfoSvc:   parameters.ModelInfoSvc,
		virtualSvc:     parameters.VirtualSvc,
		blobStore:      parameters.BlobStore,
		maxUploadBytes: parameters.MaxUploadBytes,
		logger:         parameters.Logger,
	}
}
