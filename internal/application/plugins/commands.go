package plugins

import (
	"context"
	"net/url"
	"strings"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/errs"
	"github.com/luminyra/writ"
)

// Every state-mutating use case is a typed writ.Command built once on
// Service. Pure read operations live in queries.go and approval_list.go
// without writ.Query: they need neither a transaction nor event collection.
//
// Commands share two middleware stacks, outermost first:
//
//   - plain: writ.Log (with Refused) -> writ.Validate
//     For commands that perform external I/O (HTTP fetch, OAuth network
//     exchanges, hosted cell execution, tool calls) or orchestrate multiple
//     transactions, so no database transaction stays open across network I/O.
//
//   - tx: writ.Log (with Refused) -> writ.Validate -> commit
//     For transactional write commands. commit (writ.CommitTo) opens a Store
//     transaction, collects domain events recorded on writ.Root aggregates,
//     and notifies app backends in the same transaction.
type commands struct {
	// Catalog & market writes.
	addSource     writ.Command[AddSourceRequest, plugin.Source]
	removeSource  writ.Command[RemoveSourceRequest, struct{}]
	syncSource    writ.Command[SyncSourceRequest, SyncResult]
	syncAll       writ.Command[SyncAllRequest, struct{}]
	importPackage writ.Command[ImportPackageRequest, plugin.Version]
	addRemote     writ.Command[AddRemotePluginRequest, plugin.Version]
	reviewVersion writ.Command[ReviewVersionRequest, plugin.Version]
	setAppPlugin  writ.Command[SetAppPluginRequest, plugin.AppPlugin]
	storeVersion  writ.Command[storeVersionCmd, struct{}]

	// Content plugin, publisher & report writes.
	savePublisher     writ.Command[SavePublisherRequest, plugin.Publisher]
	updatePublisher   writ.Command[UpdatePublisherRequest, plugin.Publisher]
	setMarketSettings writ.Command[SetMarketSettingsRequest, plugin.MarketSettings]
	submit            writ.Command[SubmitRequest, Submitted]
	storeSubmission   writ.Command[storeSubmissionCmd, plugin.Version]
	withdraw          writ.Command[WithdrawRequest, plugin.Version]
	reviewSubmission  writ.Command[ReviewSubmissionRequest, plugin.Version]
	suspendPlugin     writ.Command[SuspendPluginRequest, plugin.Plugin]
	report            writ.Command[ReportRequest, struct{}]
	resolveReport     writ.Command[ResolveReportRequest, plugin.Report]

	// Install, credential & OAuth writes.
	install               writ.Command[InstallRequest, *plugin.Install]
	update                writ.Command[UpdateRequest, *plugin.Install]
	uninstall             writ.Command[UninstallRequest, string]
	setCredential         writ.Command[SetCredentialRequest, string]
	deleteCredential      writ.Command[DeleteCredentialRequest, string]
	startAuthorization    writ.Command[StartAuthorizationRequest, string]
	returnAuthorization   writ.Command[ReturnAuthorizationRequest, *url.URL]
	completeAuthorization writ.Command[CompleteAuthorizationRequest, struct{}]
	finishAuthorization   writ.Command[finishAuthorizationCmd, struct{}]
	renewToken            writ.Command[renewTokenCmd, string]

	// Approval writes.
	requestApproval   writ.Command[requestApprovalCmd, *plugin.Approval]
	claimApproval     writ.Command[claimApprovalCmd, claimOutcome]
	finishApproval    writ.Command[finishApprovalCmd, *plugin.Approval]
	expireApproval    writ.Command[expireApprovalCmd, bool]
	abandonApproval   writ.Command[abandonApprovalCmd, bool]
	decideApproval    writ.Command[DecideApprovalRequest, *plugin.Approval]
	decideAppApproval writ.Command[DecideAppApprovalRequest, *plugin.Approval]
	cancelApproval    writ.Command[CancelApprovalRequest, Receipt]
	expireApprovals   writ.Command[ExpireApprovalsRequest, int]
	pruneApprovals    writ.Command[PruneApprovalsRequest, int]

	// Page & bridge writes.
	openPage         writ.Command[OpenPageRequest, OpenedPage]
	bridgeCall       writ.Command[BridgeCallRequest, *dock.Result]
	setBridgeOptions writ.Command[SetBridgeOptionsRequest, map[string]any]

	// Event writes.
	publishEvent  writ.Command[PublishEventRequest, PublishedEvent]
	deliverHosted writ.Command[DeliverHostedRequest, struct{}]
}

func (s *Service) commands() *commands {
	s.once.Do(func() {
		log := writ.Log(s.logger(), writ.RefusedWhen(Refused))
		valid := writ.Validate()
		commit := s.commit()

		plain := []writ.Layer{log, valid}
		tx := []writ.Layer{log, valid, commit}
		txWith := func(extra ...writ.Layer) []writ.Layer {
			layers := make([]writ.Layer, 0, 3+len(extra))
			layers = append(layers, log, valid)
			layers = append(layers, extra...)
			layers = append(layers, commit)
			return layers
		}

		s.cmd = commands{
			// Catalog & market.
			addSource:     writ.NewCommand("plugins.AddSource", writ.Func[AddSourceRequest, plugin.Source](s.handleAddSource), tx...),
			removeSource:  writ.NewCommand("plugins.RemoveSource", writ.Func[RemoveSourceRequest, struct{}](s.handleRemoveSource), tx...),
			syncSource:    writ.NewCommand("plugins.SyncSource", writ.Func[SyncSourceRequest, SyncResult](s.handleSync), plain...),
			syncAll:       writ.NewCommand("plugins.SyncAll", writ.Func[SyncAllRequest, struct{}](s.handleSyncAll), plain...),
			importPackage: writ.NewCommand("plugins.ImportPackage", writ.Func[ImportPackageRequest, plugin.Version](s.handleImport), plain...),
			addRemote:     writ.NewCommand("plugins.AddRemotePlugin", writ.Func[AddRemotePluginRequest, plugin.Version](s.handleAddRemote), tx...),
			reviewVersion: writ.NewCommand("plugins.ReviewVersion", writ.Func[ReviewVersionRequest, plugin.Version](s.handleReview),
				txWith(writ.OnSuccess(func(_ context.Context, r ReviewVersionRequest, _ plugin.Version) {
					s.tools.forget(r.PluginID)
				}))...),
			setAppPlugin: writ.NewCommand("plugins.SetAppPlugin", writ.Func[SetAppPluginRequest, plugin.AppPlugin](s.handleSetAppPlugin),
				txWith(writ.OnSuccess(func(_ context.Context, r SetAppPluginRequest, _ plugin.AppPlugin) {
					s.tools.forget(r.AppPlugin.PluginID)
				}))...),
			storeVersion: writ.NewCommand("plugins.StoreVersion", writ.Func[storeVersionCmd, struct{}](s.handleStoreVersion), tx...),

			// Content plugins, publishers & reports.
			savePublisher:     writ.NewCommand("plugins.SavePublisher", writ.Func[SavePublisherRequest, plugin.Publisher](s.handleSavePublisher), tx...),
			updatePublisher:   writ.NewCommand("plugins.UpdatePublisher", writ.Func[UpdatePublisherRequest, plugin.Publisher](s.handleUpdatePublisher), tx...),
			setMarketSettings: writ.NewCommand("plugins.SetMarketSettings", writ.Func[SetMarketSettingsRequest, plugin.MarketSettings](s.handleSetMarketSettings), tx...),
			submit:            writ.NewCommand("plugins.Submit", writ.Func[SubmitRequest, Submitted](s.handleSubmit), plain...),
			storeSubmission:   writ.NewCommand("plugins.StoreSubmission", writ.Func[storeSubmissionCmd, plugin.Version](s.handleStoreSubmission), tx...),
			withdraw: writ.NewCommand("plugins.Withdraw", writ.Func[WithdrawRequest, plugin.Version](s.handleWithdraw),
				txWith(writ.OnSuccess(func(ctx context.Context, _ WithdrawRequest, v plugin.Version) {
					s.dropPackage(ctx, v)
				}))...),
			reviewSubmission: writ.NewCommand("plugins.ReviewSubmission", writ.Func[ReviewSubmissionRequest, plugin.Version](s.handleReviewSubmission), tx...),
			suspendPlugin:    writ.NewCommand("plugins.SuspendPlugin", writ.Func[SuspendPluginRequest, plugin.Plugin](s.handleSuspendPlugin), tx...),
			report:           writ.NewCommand("plugins.Report", writ.Func[ReportRequest, struct{}](s.handleReport), tx...),
			resolveReport:    writ.NewCommand("plugins.ResolveReport", writ.Func[ResolveReportRequest, plugin.Report](s.handleResolveReport), tx...),

			// Installs, credentials & OAuth.
			install: writ.NewCommand("plugins.Install", writ.Func[InstallRequest, *plugin.Install](s.handleInstall), tx...),
			update: writ.NewCommand("plugins.UpdateInstall", writ.Func[UpdateRequest, *plugin.Install](s.handleUpdate),
				txWith(writ.OnSuccess(func(_ context.Context, r UpdateRequest, in *plugin.Install) {
					if in != nil && !r.Change.Empty() {
						s.tools.forget(in.PluginID)
					}
				}))...),
			uninstall: writ.NewCommand("plugins.Uninstall", writ.Func[UninstallRequest, string](s.handleUninstall),
				txWith(writ.OnSuccess(func(_ context.Context, _ UninstallRequest, pluginID string) {
					s.tools.forget(pluginID)
				}))...),
			setCredential: writ.NewCommand("plugins.SetCredential", writ.Func[SetCredentialRequest, string](s.handleSetCredential),
				txWith(writ.OnSuccess(func(_ context.Context, _ SetCredentialRequest, pluginID string) {
					s.tools.forget(pluginID)
				}))...),
			deleteCredential: writ.NewCommand("plugins.DeleteCredential", writ.Func[DeleteCredentialRequest, string](s.handleDeleteCredential),
				txWith(writ.OnSuccess(func(_ context.Context, _ DeleteCredentialRequest, pluginID string) {
					s.tools.forget(pluginID)
				}))...),
			startAuthorization:    writ.NewCommand("plugins.StartAuthorization", writ.Func[StartAuthorizationRequest, string](s.handleStartAuthorization), plain...),
			returnAuthorization:   writ.NewCommand("plugins.ReturnAuthorization", writ.Func[ReturnAuthorizationRequest, *url.URL](s.handleReturnAuthorization), plain...),
			completeAuthorization: writ.NewCommand("plugins.CompleteAuthorization", writ.Func[CompleteAuthorizationRequest, struct{}](s.handleCompleteAuthorization), plain...),
			finishAuthorization: writ.NewCommand("plugins.FinishAuthorization", writ.Func[finishAuthorizationCmd, struct{}](s.handleFinishAuthorization),
				txWith(writ.OnSuccess(func(_ context.Context, r finishAuthorizationCmd, _ struct{}) {
					s.tools.forgetInstall(r.state.InstallID)
				}))...),
			renewToken: writ.NewCommand("plugins.RenewToken", writ.Func[renewTokenCmd, string](s.handleRenewToken), tx...),

			// Approvals.
			requestApproval:   writ.NewCommand("plugins.RequestApproval", writ.Func[requestApprovalCmd, *plugin.Approval](s.handleRequestApproval), tx...),
			claimApproval:     writ.NewCommand("plugins.ClaimApproval", writ.Func[claimApprovalCmd, claimOutcome](s.handleClaimApproval), txWith(settled[claimApprovalCmd, claimOutcome]())...),
			finishApproval:    writ.NewCommand("plugins.FinishApproval", writ.Func[finishApprovalCmd, *plugin.Approval](s.handleFinishApproval), tx...),
			expireApproval:    writ.NewCommand("plugins.ExpireApproval", writ.Func[expireApprovalCmd, bool](s.handleExpireApproval), tx...),
			abandonApproval:   writ.NewCommand("plugins.AbandonApproval", writ.Func[abandonApprovalCmd, bool](s.handleAbandonApproval), tx...),
			decideApproval:    writ.NewCommand("plugins.DecideApproval", writ.Func[DecideApprovalRequest, *plugin.Approval](s.handleDecide), plain...),
			decideAppApproval: writ.NewCommand("plugins.DecideAppApproval", writ.Func[DecideAppApprovalRequest, *plugin.Approval](s.handleDecideForApp), plain...),
			cancelApproval:    writ.NewCommand("plugins.CancelApproval", writ.Func[CancelApprovalRequest, Receipt](s.handleCancelApproval), plain...),
			expireApprovals:   writ.NewCommand("plugins.ExpireApprovals", writ.Func[ExpireApprovalsRequest, int](s.handleExpireApprovals), plain...),
			pruneApprovals:    writ.NewCommand("plugins.PruneApprovals", writ.Func[PruneApprovalsRequest, int](s.handlePruneApprovals), plain...),

			// Pages & bridge.
			openPage:         writ.NewCommand("plugins.OpenPage", writ.Func[OpenPageRequest, OpenedPage](s.handleOpenPage), plain...),
			bridgeCall:       writ.NewCommand("plugins.BridgeCall", writ.Func[BridgeCallRequest, *dock.Result](s.handleBridgeCall), plain...),
			setBridgeOptions: writ.NewCommand("plugins.SetBridgeOptions", writ.Func[SetBridgeOptionsRequest, map[string]any](s.handleSetBridgeOptions), plain...),

			// Events.
			publishEvent:  writ.NewCommand("plugins.PublishEvent", writ.Func[PublishEventRequest, PublishedEvent](s.handlePublishEvent), tx...),
			deliverHosted: writ.NewCommand("plugins.DeliverHosted", writ.Func[DeliverHostedRequest, struct{}](s.handleDeliverHosted), plain...),
		}
	})
	return &s.cmd
}

// commit runs a command in a transaction and tells the app's backend of
// the events of the aggregates it saved, in the same transaction.
func (s *Service) commit() writ.Middleware {
	return writ.CommitTo(s.o.Store, func(ctx context.Context, events []writ.Event) error {
		return s.notify(ctx, events...)
	})
}

// settledOutcome is the result of a transactional command that may commit
// state and events (such as expiring a late approval) and still surface a
// domain error to its caller.
type settledOutcome interface{ outcomeErr() error }

// settled surfaces a committed outcome's error outside the transaction layer,
// preserving the outcome value alongside the error.
func settled[In any, Out settledOutcome]() writ.Decorator[In, Out] {
	return func(_ writ.Info, next writ.Handler[In, Out]) writ.Handler[In, Out] {
		return writ.Func[In, Out](func(ctx context.Context, in In) (Out, error) {
			out, err := next.Handle(ctx, in)
			if err == nil {
				err = out.outcomeErr()
			}
			return out, err
		})
	}
}

// Refused reports whether err is a domain refusal (a BERTH_ error other than
// unavailability), so writ.Log records it at info rather than error level.
func Refused(err error) bool {
	code, ok := errs.Code.Outer(err)
	return ok && strings.HasPrefix(code, "BERTH_") && code != "BERTH_UNAVAILABLE"
}
