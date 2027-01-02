package rpc

import (
	"context"
	"encoding/json"
	"time"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/berth/internal/adapter/audit"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/wake"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// PluginServer implements PluginService.
type PluginServer struct {
	pluginv1.UnimplementedPluginServiceServer
	Plugins *plugins.Service
	Auth    Auth
}

var _ pluginv1.PluginServiceServer = (*PluginServer)(nil)

func (s *PluginServer) ListPlugins(ctx context.Context, r *pluginv1.ListPluginsRequest) (*pluginv1.ListPluginsResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	q, err := marketQuery(r)
	if err != nil {
		return nil, err
	}
	list, next, err := s.Plugins.ListPlugins(ctx, c, q)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListPluginsResponse{NextPageToken: next}
	for _, p := range list {
		out.Plugins = append(out.Plugins, pluginOf(p))
	}
	return out, nil
}

func (s *PluginServer) GetPlugin(ctx context.Context, r *pluginv1.GetPluginRequest) (*pluginv1.GetPluginResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	p, v, err := s.Plugins.GetPlugin(ctx, c, r.GetPluginId())
	if err != nil {
		return nil, err
	}
	out := versionOf(v)
	if v.OwnerApp != "" {
		out.ReviewNote = "" // the admin wrote it to the publisher
	}
	return &pluginv1.GetPluginResponse{Plugin: pluginOf(p), Version: out, ChecksExpectedVersion: true}, nil
}

func (s *PluginServer) ReadPluginFile(ctx context.Context, r *pluginv1.ReadPluginFileRequest) (*pluginv1.ReadPluginFileResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	text, truncated, err := s.Plugins.PreviewFile(ctx, c, r.GetPluginId(), r.GetPath())
	if err != nil {
		return nil, err
	}
	return &pluginv1.ReadPluginFileResponse{Path: r.GetPath(), Text: text, Truncated: truncated}, nil
}

func (s *PluginServer) ReportPlugin(ctx context.Context, r *pluginv1.ReportPluginRequest) (*emptypb.Empty, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, s.Plugins.Report(ctx, plugins.ReportRequest{Caller: c, PluginID: r.GetPluginId(), Reason: r.GetReason(), Note: r.GetNote()})
}

func (s *PluginServer) ListInstalls(ctx context.Context, r *pluginv1.ListInstallsRequest) (*pluginv1.ListInstallsResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	if org := r.GetOrganizationId(); org != "" && org != c.Org {
		return nil, plugin.Invalid("organization_id", "must be the organization the caller acts in")
	}
	list, err := s.Plugins.ListInstalls(ctx, c)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListInstallsResponse{}
	for _, i := range list {
		w := installOf(i)
		w.Plugin = pluginOf(i.Plugin)
		out.Installs = append(out.Installs, w)
	}
	return out, nil
}

func (s *PluginServer) info(ctx context.Context, c plugins.Caller, in *plugin.Install) (*pluginv1.Install, error) {
	i, err := s.Plugins.GetInstall(ctx, c, in.ID())
	if err != nil {
		return nil, err
	}
	return installOf(i), nil
}

func (s *PluginServer) InstallPlugin(ctx context.Context, r *pluginv1.InstallPluginRequest) (*pluginv1.Install, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	scope := plugin.UserScope
	if r.GetScope() == pluginv1.Scope_SCOPE_ORG {
		scope = plugin.OrgScope
	}
	in, err := s.Plugins.Install(ctx, plugins.InstallRequest{Caller: c, PluginID: r.GetPluginId(), Scope: scope, ExpectedVersion: r.GetExpectedVersion(),
		Owner: r.GetOrganizationId(), Options: r.GetOptions().AsMap(), Disabled: r.GetDisabled(), AcceptScripts: r.GetAcceptScripts()})
	if err != nil {
		return nil, err
	}
	return s.info(ctx, c, in)
}

func (s *PluginServer) UpdateInstall(ctx context.Context, r *pluginv1.UpdateInstallRequest) (*pluginv1.Install, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	ch := plugin.Change{Enabled: r.Enabled, AgentsDefault: r.AgentsDefault, Permissions: permissionsFrom(r.GetToolPermissions()),
		Agents: r.GetAgents(), ClearAgents: r.GetClearAgents()}
	if r.Options != nil {
		ch.Options = r.GetOptions().AsMap()
	}
	if r.Version != nil {
		v := r.GetVersion()
		if v == "latest" {
			cur, err := s.Plugins.GetInstall(ctx, c, r.GetInstallId())
			if err != nil {
				return nil, err
			}
			_, latest, err := s.Plugins.GetPlugin(ctx, c, cur.Install.PluginID)
			if err != nil {
				return nil, err
			}
			v = latest.Version
		}
		ch.Version = &v
	}
	in, err := s.Plugins.UpdateInstall(ctx, plugins.UpdateRequest{Caller: c, InstallID: r.GetInstallId(), Change: ch, Revision: r.GetRevision(), AcceptScripts: r.GetAcceptScripts()})
	if err != nil {
		return nil, err
	}
	return s.info(ctx, c, in)
}

func (s *PluginServer) UninstallPlugin(ctx context.Context, r *pluginv1.UninstallPluginRequest) (*emptypb.Empty, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, s.Plugins.Uninstall(ctx, plugins.UninstallRequest{Caller: c, InstallID: r.GetInstallId()})
}

func (s *PluginServer) SetCredential(ctx context.Context, r *pluginv1.SetCredentialRequest) (*pluginv1.Install, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.Plugins.SetCredential(ctx, c, r.GetInstallId(), r.GetName(), r.GetValue()); err != nil {
		return nil, err
	}
	i, err := s.Plugins.GetInstall(ctx, c, r.GetInstallId())
	if err != nil {
		return nil, err
	}
	return installOf(i), nil
}

func (s *PluginServer) DeleteCredential(ctx context.Context, r *pluginv1.DeleteCredentialRequest) (*pluginv1.Install, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.Plugins.DeleteCredential(ctx, c, r.GetInstallId(), r.GetName()); err != nil {
		return nil, err
	}
	i, err := s.Plugins.GetInstall(ctx, c, r.GetInstallId())
	if err != nil {
		return nil, err
	}
	return installOf(i), nil
}

func (s *PluginServer) StartAuthorization(ctx context.Context, r *pluginv1.StartAuthorizationRequest) (*pluginv1.StartAuthorizationResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	u, err := s.Plugins.StartAuthorization(ctx, c, r.GetInstallId(), r.GetReturnUrl())
	if err != nil {
		return nil, err
	}
	return &pluginv1.StartAuthorizationResponse{AuthorizationUrl: u, ExpireTime: timestamppb.New(time.Now().Add(10 * time.Minute))}, nil
}

func (s *PluginServer) CompleteAuthorization(ctx context.Context, r *pluginv1.CompleteAuthorizationRequest) (*pluginv1.Install, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.Plugins.CompleteAuthorization(ctx, c, r.GetInstallId(), r.GetTicket()); err != nil {
		return nil, err
	}
	i, err := s.Plugins.GetInstall(ctx, c, r.GetInstallId())
	if err != nil {
		return nil, err
	}
	return installOf(i), nil
}

func (s *PluginServer) ListApprovals(ctx context.Context, r *pluginv1.ListApprovalsRequest) (*pluginv1.ListApprovalsResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	q, err := approvalQuery(r.GetState(), r.GetCallerId(), r.GetCursor(), r.GetLimit())
	if err != nil {
		return nil, err
	}
	if q.State == "" && !r.GetAll() {
		q.State = plugin.ApprovalPending
	}
	list, err := s.Plugins.Approvals(ctx, c, q)
	if err != nil {
		return nil, err
	}
	return approvalsOf(list), nil
}

func (s *PluginServer) DecideApproval(ctx context.Context, r *pluginv1.DecideApprovalRequest) (*pluginv1.Approval, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.Plugins.Decide(ctx, c, r.GetApprovalId(), r.GetApprove(), r.GetReason())
	if err != nil {
		return nil, err
	}
	return approvalOf(a), nil
}

func (s *PluginServer) ListInstallTools(ctx context.Context, r *pluginv1.ListInstallToolsRequest) (*pluginv1.ListInstallToolsResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	tools, err := s.Plugins.InstallTools(ctx, c, r.GetInstallId())
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListInstallToolsResponse{}
	for _, t := range tools {
		w := toolOf(t.Tool)
		w.Name, w.Permission = t.Name, permissionOf(t.Permission)
		out.Tools = append(out.Tools, w)
	}
	return out, nil
}

func (s *PluginServer) OpenPage(ctx context.Context, r *pluginv1.OpenPageRequest) (*pluginv1.OpenPageResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.Plugins.OpenPage(ctx, c, r.GetInstallId(), r.GetPageId())
	if err != nil {
		return nil, err
	}
	return &pluginv1.OpenPageResponse{Url: p.URL, Token: p.Token, BridgeUrl: p.BridgeURL, ExpireTime: ts(p.Expires),
		Permissions: p.Permissions, Options: structOf(p.Options)}, nil
}

// BridgeServer implements BridgeService for plugin pages.
type BridgeServer struct {
	pluginv1.UnimplementedBridgeServiceServer
	Plugins *plugins.Service
	Auth    Auth
}

var _ pluginv1.BridgeServiceServer = (*BridgeServer)(nil)

func (s *BridgeServer) CallTool(ctx context.Context, r *pluginv1.CallToolRequest) (*pluginv1.CallToolResponse, error) {
	b, err := s.Auth.Page(ctx)
	if err != nil {
		return nil, err
	}
	args, err := json.Marshal(r.GetArguments().AsMap())
	if err != nil {
		return nil, plugin.Invalid("arguments", err.Error())
	}
	res, err := s.Plugins.BridgeCall(ctx, b, r.GetTool(), args)
	if err != nil {
		return nil, err
	}
	return resultOf(res)
}

func (s *BridgeServer) GetOptions(ctx context.Context, _ *pluginv1.GetOptionsRequest) (*pluginv1.Options, error) {
	b, err := s.Auth.Page(ctx)
	if err != nil {
		return nil, err
	}
	o, err := s.Plugins.BridgeOptions(ctx, b)
	if err != nil {
		return nil, err
	}
	return &pluginv1.Options{Values: structOf(o)}, nil
}

func (s *BridgeServer) SetOptions(ctx context.Context, r *pluginv1.SetOptionsRequest) (*pluginv1.Options, error) {
	b, err := s.Auth.Page(ctx)
	if err != nil {
		return nil, err
	}
	o, err := s.Plugins.SetBridgeOptions(ctx, b, r.GetValues().AsMap())
	if err != nil {
		return nil, err
	}
	return &pluginv1.Options{Values: structOf(o)}, nil
}

// AdminServer implements AdminService. What an app's admins do with content
// plugins is in publishers.go.
type AdminServer struct {
	pluginv1.UnimplementedAdminServiceServer
	Plugins *plugins.Service
	Auth    Auth
	// Audit reads the audit trail; nil answers no events.
	Audit *audit.Wake
}

var _ pluginv1.AdminServiceServer = (*AdminServer)(nil)

func (s *AdminServer) AddSource(ctx context.Context, r *pluginv1.AddSourceRequest) (*pluginv1.Source, error) {
	if _, err := s.Auth.Operator(ctx); err != nil {
		return nil, err
	}
	src, err := s.Plugins.AddSource(ctx, plugin.Source{URL: r.GetUrl(), NPMURL: r.GetNpmUrl(), DistURL: r.GetDistUrl(), Trusted: r.GetTrusted()})
	if err != nil {
		return nil, err
	}
	return sourceOf(src), nil
}

func (s *AdminServer) ListSources(ctx context.Context, _ *pluginv1.ListSourcesRequest) (*pluginv1.ListSourcesResponse, error) {
	if _, err := s.Auth.Operator(ctx); err != nil {
		return nil, err
	}
	list, err := s.Plugins.Sources(ctx)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListSourcesResponse{}
	for _, src := range list {
		out.Sources = append(out.Sources, sourceOf(src))
	}
	return out, nil
}

func (s *AdminServer) RemoveSource(ctx context.Context, r *pluginv1.RemoveSourceRequest) (*emptypb.Empty, error) {
	if _, err := s.Auth.Operator(ctx); err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, s.Plugins.RemoveSource(ctx, r.GetSourceId())
}

func (s *AdminServer) SyncSource(ctx context.Context, r *pluginv1.SyncSourceRequest) (*pluginv1.SyncSourceResponse, error) {
	if _, err := s.Auth.Operator(ctx); err != nil {
		return nil, err
	}
	res, err := s.Plugins.Sync(ctx, r.GetSourceId())
	if err != nil && res.Source.ID == "" {
		return nil, err
	}
	return &pluginv1.SyncSourceResponse{Source: sourceOf(res.Source), Added: res.Added, Skipped: res.Skipped}, nil
}

func (s *AdminServer) ImportPackage(ctx context.Context, r *pluginv1.ImportPackageRequest) (*pluginv1.Version, error) {
	if _, err := s.Auth.Operator(ctx); err != nil {
		return nil, err
	}
	v, err := s.Plugins.Import(ctx, r.GetPluginId(), r.GetTarball(), r.GetIntegrity(), r.GetApprove())
	if err != nil {
		return nil, err
	}
	return versionOf(v), nil
}

func (s *AdminServer) AddRemotePlugin(ctx context.Context, r *pluginv1.AddRemotePluginRequest) (*pluginv1.Version, error) {
	if _, err := s.Auth.Operator(ctx); err != nil {
		return nil, err
	}
	v, err := s.Plugins.AddRemote(ctx, r.GetPluginId(), r.GetVersion(), json.RawMessage(r.GetManifestJson()), r.GetApprove())
	if err != nil {
		return nil, err
	}
	return versionOf(v), nil
}

func (s *AdminServer) ListVersions(ctx context.Context, r *pluginv1.ListVersionsRequest) (*pluginv1.ListVersionsResponse, error) {
	if _, err := s.Auth.Operator(ctx); err != nil {
		return nil, err
	}
	list, err := s.Plugins.Versions(ctx, r.GetPluginId())
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListVersionsResponse{}
	for _, v := range list {
		out.Versions = append(out.Versions, versionOf(v))
	}
	return out, nil
}

func (s *AdminServer) ReviewVersion(ctx context.Context, r *pluginv1.ReviewVersionRequest) (*pluginv1.Version, error) {
	if _, err := s.Auth.Operator(ctx); err != nil {
		return nil, err
	}
	v, err := s.Plugins.Review(ctx, r.GetPluginId(), r.GetVersion(), reviewFrom(r.GetReview()), r.GetNote())
	if err != nil {
		return nil, err
	}
	return versionOf(v), nil
}

func (s *AdminServer) ListCatalog(ctx context.Context, _ *pluginv1.ListCatalogRequest) (*pluginv1.ListCatalogResponse, error) {
	if _, err := s.Auth.Operator(ctx); err != nil {
		return nil, err
	}
	list, err := s.Plugins.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListCatalogResponse{}
	for _, p := range list {
		out.Plugins = append(out.Plugins, pluginOf(p))
	}
	return out, nil
}

func (s *AdminServer) SetAppPlugin(ctx context.Context, r *pluginv1.SetAppPluginRequest) (*pluginv1.AppPlugin, error) {
	k, err := s.Auth.Admin(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.Plugins.SetAppPlugin(ctx, plugin.AppPlugin{App: k.App, PluginID: r.GetPluginId(), Allowed: r.GetAllowed(),
		Pinned: r.GetPinnedVersion(), Permissions: permissionsFrom(r.GetToolPermissions())})
	if err != nil {
		return nil, err
	}
	return appPluginOf(a), nil
}

func (s *AdminServer) ListAppPlugins(ctx context.Context, _ *pluginv1.ListAppPluginsRequest) (*pluginv1.ListAppPluginsResponse, error) {
	k, err := s.Auth.Admin(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.Plugins.AppPlugins(ctx, k.App)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListAppPluginsResponse{}
	for _, a := range list {
		out.Plugins = append(out.Plugins, appPluginOf(a))
	}
	return out, nil
}

func (s *AdminServer) ListAppApprovals(ctx context.Context, r *pluginv1.ListAppApprovalsRequest) (*pluginv1.ListApprovalsResponse, error) {
	k, err := s.Auth.Admin(ctx)
	if err != nil {
		return nil, err
	}
	q, err := approvalQuery(r.GetState(), r.GetCallerId(), r.GetCursor(), r.GetLimit())
	if err != nil {
		return nil, err
	}
	list, err := s.Plugins.AppApprovals(ctx, k.App, q)
	if err != nil {
		return nil, err
	}
	return approvalsOf(list), nil
}

func (s *AdminServer) DecideAppApproval(ctx context.Context, r *pluginv1.DecideAppApprovalRequest) (*pluginv1.Approval, error) {
	k, err := s.Auth.Admin(ctx)
	if err != nil {
		return nil, err
	}
	by := r.GetDecidedBy()
	if k.ConsoleUser != "" {
		by = k.ConsoleUser
	}
	a, err := s.Plugins.DecideForApp(ctx, k.App, r.GetApprovalId(), r.GetApprove(), r.GetReason(), by)
	if err != nil {
		return nil, err
	}
	return approvalOf(a), nil
}

func (s *AdminServer) PublishEvent(ctx context.Context, r *pluginv1.PublishEventRequest) (*pluginv1.PublishEventResponse, error) {
	k, err := s.Auth.Admin(ctx)
	if err != nil {
		return nil, err
	}
	e := plugins.AppEvent{App: k.App, Type: r.GetType(), ID: r.GetId(), Users: r.GetUserIds(), Org: r.GetOrganizationId()}
	if r.GetDataJson() != "" {
		e.Data = json.RawMessage(r.GetDataJson())
	}
	id, n, err := s.Plugins.PublishEvent(ctx, e)
	if err != nil {
		return nil, err
	}
	return &pluginv1.PublishEventResponse{Queued: int32(n), Id: id}, nil //nolint:gosec // bounded by the installs of 100 users
}

func (s *AdminServer) ListAudit(ctx context.Context, r *pluginv1.ListAuditRequest) (*pluginv1.ListAuditResponse, error) {
	k, err := s.Auth.Admin(ctx)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListAuditResponse{}
	if s.Audit == nil {
		return out, nil
	}
	page, err := s.Audit.Query(ctx, k.App, wake.Query{Cursor: r.GetCursor(), Limit: int(r.GetLimit()), ResourceID: r.GetInstallId(), ActorID: r.GetActorId()})
	if err != nil {
		return nil, err
	}
	for _, e := range page.Events {
		attrs, err := json.Marshal(e.Attrs)
		if err != nil {
			return nil, err
		}
		out.Events = append(out.Events, &pluginv1.AuditEvent{
			Id: e.ID, OccurTime: ts(e.OccurredAt), ActorKind: string(e.Actor.Kind), ActorId: e.Actor.ID, OnBehalfOf: e.Actor.OnBehalfOf.ID,
			Action: e.Action, ResourceType: e.Resource.Type, ResourceId: e.Resource.ID, Outcome: string(e.Outcome), Reason: e.Reason, AttrsJson: string(attrs),
		})
	}
	out.NextCursor = page.Next
	return out, nil
}
