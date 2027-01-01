package config

import (
	"github.com/dapr/go-sdk/actor"
	daprclient "github.com/dapr/go-sdk/client"

	"github.com/lonegunmanb/sofa/nib/actorrt"
	"github.com/lonegunmanb/sofa/nib/daprhost"
)

// hostedConfigLogic wraps the pure ConfigLogic with host-only Dapr client
// injection, keeping logic.go free of external runtime imports and fields.
type hostedConfigLogic struct {
	*ConfigLogic
	daprClient daprclient.Client
}

func newHostedConfigLogic(client daprclient.Client) *hostedConfigLogic {
	return &hostedConfigLogic{ConfigLogic: NewConfigLogic(), daprClient: client}
}

// NewHostedConfigActor builds ConfigActor with the hosted committed-only Dapr
// state-manager binding for client. Hosts registering the Dapr actor should use
// this constructor instead of NewConfigActor + NewConfigLogic so activation
// replaces the SDK's post-failure activation cache with daprhost's implementation.
func NewHostedConfigActor(actorID string, cfg actorrt.Config[ConfigCtrl, ConfigDomain], client daprclient.Client) *ConfigActor {
	return NewConfigActor(actorID, cfg, newHostedConfigLogic(client))
}

// SetStateManager binds the hosted actor to daprhost.NewActorStateManager when a
// Dapr client was injected. The default SDK state manager keeps a failed staged
// envelope in its activation cache after Flush, which would expose uncommitted
// writes to subsequent RPCs; daprhost clears staged and cached state on Flush.
// Direct state-manager injection is preserved for MemHarness unit tests.
func (a *ConfigActor) SetStateManager(sm actor.StateManagerContext) {
	if a == nil {
		return
	}
	if logic, ok := a.logic.(*hostedConfigLogic); ok && logic != nil && logic.daprClient != nil {
		if bound := daprhost.NewActorStateManager(a.Type(), a.ID(), logic.daprClient); bound != nil {
			a.ServerImplBaseCtx.SetStateManager(bound)
			return
		}
	}
	a.ServerImplBaseCtx.SetStateManager(sm)
}
