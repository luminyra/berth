package rpc

import (
	"encoding/json"
	"time"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func ts(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

func runtimeOf(r plugin.Runtime) pluginv1.Runtime {
	switch r {
	case plugin.Hosted:
		return pluginv1.Runtime_RUNTIME_HOSTED
	case plugin.Remote:
		return pluginv1.Runtime_RUNTIME_REMOTE
	case plugin.ContentOnly:
		return pluginv1.Runtime_RUNTIME_CONTENT
	}
	return pluginv1.Runtime_RUNTIME_UNSPECIFIED
}

func marketQuery(r *pluginv1.ListPluginsRequest) (plugins.MarketQuery, error) {
	q := plugins.MarketQuery{Query: r.GetQuery(), Limit: int(r.GetPageSize()), Cursor: r.GetPageToken()}
	switch r.GetRuntime() {
	case pluginv1.Runtime_RUNTIME_UNSPECIFIED:
	case pluginv1.Runtime_RUNTIME_HOSTED:
		q.Runtime = plugin.Hosted
	case pluginv1.Runtime_RUNTIME_REMOTE:
		q.Runtime = plugin.Remote
	case pluginv1.Runtime_RUNTIME_CONTENT:
		q.Runtime = plugin.ContentOnly
	default:
		return q, plugin.Invalid("runtime", "unknown runtime")
	}
	switch r.GetOrigin() {
	case pluginv1.Origin_ORIGIN_UNSPECIFIED:
	case pluginv1.Origin_ORIGIN_OFFICIAL:
		q.Origin = plugin.OfficialOrigin
	case pluginv1.Origin_ORIGIN_COMMUNITY:
		q.Origin = plugin.CommunityOrigin
	default:
		return q, plugin.Invalid("origin", "unknown origin")
	}
	return q, nil
}

func permissionOf(p plugin.Permission) pluginv1.Permission { return pluginv1.Permission(p) }

func permissionFrom(p pluginv1.Permission) plugin.Permission {
	if p < 0 || p > pluginv1.Permission_PERMISSION_DENY {
		return plugin.Unset
	}
	return plugin.Permission(p)
}

func permissionsOf(m map[string]plugin.Permission) map[string]pluginv1.Permission {
	out := make(map[string]pluginv1.Permission, len(m))
	for k, v := range m {
		out[k] = permissionOf(v)
	}
	return out
}

func permissionsFrom(m map[string]pluginv1.Permission) map[string]plugin.Permission {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]plugin.Permission, len(m))
	for k, v := range m {
		out[k] = permissionFrom(v)
	}
	return out
}

func reviewOf(r plugin.Review) pluginv1.Review {
	switch r {
	case plugin.Pending:
		return pluginv1.Review_REVIEW_PENDING
	case plugin.Approved:
		return pluginv1.Review_REVIEW_APPROVED
	case plugin.Rejected:
		return pluginv1.Review_REVIEW_REJECTED
	case plugin.Withdrawn:
		return pluginv1.Review_REVIEW_WITHDRAWN
	}
	return pluginv1.Review_REVIEW_UNSPECIFIED
}

func reviewFrom(r pluginv1.Review) plugin.Review {
	switch r {
	case pluginv1.Review_REVIEW_APPROVED:
		return plugin.Approved
	case pluginv1.Review_REVIEW_REJECTED:
		return plugin.Rejected
	case pluginv1.Review_REVIEW_PENDING:
		return plugin.Pending
	case pluginv1.Review_REVIEW_WITHDRAWN:
		return plugin.Withdrawn
	}
	return ""
}

func pluginOf(p plugin.Plugin) *pluginv1.Plugin {
	return &pluginv1.Plugin{Id: p.ID, Package: p.Package, Name: p.Name, Runtime: runtimeOf(p.Runtime), Kind: p.Kind,
		Summary: p.Summary, Summaries: p.Summaries, Icon: p.Icon, LatestVersion: p.Latest, SourceId: p.SourceID,
		Publisher: publisherInfoOf(p.Publisher), HasScripts: p.HasScripts, Suspended: p.Stopped()}
}

func publisherInfoOf(p plugin.Publisher) *pluginv1.PublisherInfo {
	if p.ID == "" {
		return nil
	}
	return &pluginv1.PublisherInfo{Id: p.ID, Name: p.Name, Official: p.Official, Verified: p.Verified}
}

func publisherOf(p plugin.Publisher) *pluginv1.Publisher {
	if p.ID == "" {
		return nil
	}
	return &pluginv1.Publisher{Id: p.ID, AppId: p.App, UserId: p.User, Official: p.Official, Verified: p.Verified, Suspended: p.Suspended,
		Name: p.Name, CreateTime: ts(p.CreatedAt), UpdateTime: ts(p.UpdatedAt)}
}

func filesOf(files []plugin.File) []*pluginv1.ContentFile {
	out := make([]*pluginv1.ContentFile, len(files))
	for i, f := range files {
		out[i] = &pluginv1.ContentFile{Path: f.Path, Size: int32(f.Size), Sha256: f.SHA256} //nolint:gosec // a package has at most 4 MiB
	}
	return out
}

func findingsOf(found []plugin.Finding) []*pluginv1.Finding {
	out := make([]*pluginv1.Finding, len(found))
	for i, f := range found {
		out[i] = &pluginv1.Finding{Code: f.Code, Path: f.Path, Detail: f.Detail}
	}
	return out
}

func filesFrom(files []*pluginv1.SubmissionFile) []plugin.FileData {
	out := make([]plugin.FileData, len(files))
	for i, f := range files {
		out[i] = plugin.FileData{Path: f.GetPath(), Data: f.GetData()}
	}
	return out
}

func submissionFrom(r *pluginv1.SubmitPluginRequest) plugins.Submission {
	return plugins.Submission{PluginID: r.GetPluginId(), Name: r.GetName(), Summary: r.GetSummary(), Icon: r.GetIcon(), Version: r.GetVersion(),
		ReleaseNote: r.GetReleaseNote(), Archive: r.GetArchive(), Files: filesFrom(r.GetFiles())}
}

func submittedOf(s plugins.Submitted) *pluginv1.SubmitPluginResponse {
	out := &pluginv1.SubmitPluginResponse{Findings: findingsOf(s.Findings)}
	if s.Version.PluginID != "" {
		out.Version = versionOf(s.Version)
	}
	return out
}

func appSubmissionOf(s plugins.ReviewedSubmission) *pluginv1.AppSubmission {
	out := &pluginv1.AppSubmission{Plugin: pluginOf(s.Plugin), Version: versionOf(s.Version)}
	if s.Previous != nil {
		out.Previous = versionOf(*s.Previous)
	}
	return out
}

func reportOf(r plugin.Report) *pluginv1.Report {
	state := pluginv1.ReportState_REPORT_STATE_OPEN
	if r.State == plugin.ReportResolved {
		state = pluginv1.ReportState_REPORT_STATE_RESOLVED
	}
	return &pluginv1.Report{Id: r.ID, PluginId: r.PluginID, PluginName: r.PluginName, UserId: r.User, Reason: r.Reason, Note: r.Note, State: state,
		ResolveNote: r.ResolveNote, ResolvedBy: r.ResolvedBy, CreateTime: ts(r.CreatedAt), ResolveTime: ts(r.ResolvedAt)}
}

func reportStateFrom(s pluginv1.ReportState) (plugin.ReportState, error) {
	switch s {
	case pluginv1.ReportState_REPORT_STATE_UNSPECIFIED:
		return "", nil
	case pluginv1.ReportState_REPORT_STATE_OPEN:
		return plugin.ReportOpen, nil
	case pluginv1.ReportState_REPORT_STATE_RESOLVED:
		return plugin.ReportResolved, nil
	}
	return "", plugin.Invalid("state", "unknown report state")
}

//nolint:gosec // Settle bounds the limits
func settingsOf(m plugin.MarketSettings) *pluginv1.MarketSettings {
	return &pluginv1.MarketSettings{SubmissionsOpen: m.Open, MaxPackageBytes: int32(m.MaxPackage), MaxPluginsPerPublisher: int32(m.MaxPlugins),
		MaxPendingPerPublisher: int32(m.MaxPending), ReservedWords: m.ReservedWords, ScriptModules: m.ScriptModules, Revision: m.Revision}
}

func settingsFrom(m *pluginv1.MarketSettings) plugin.MarketSettings {
	return plugin.MarketSettings{Open: m.GetSubmissionsOpen(), MaxPackage: int(m.GetMaxPackageBytes()), MaxPlugins: int(m.GetMaxPluginsPerPublisher()),
		MaxPending: int(m.GetMaxPendingPerPublisher()), ReservedWords: m.GetReservedWords(), ScriptModules: m.GetScriptModules(), Revision: m.GetRevision()}
}

func toolOf(t plugin.Tool) *pluginv1.Tool {
	return &pluginv1.Tool{Name: t.Name, Description: t.Description, InputSchemaJson: string(t.Input), Permission: permissionOf(t.Permission), ReadOnly: t.ReadOnly}
}

func versionOf(v plugin.Version) *pluginv1.Version {
	m := v.Manifest
	out := &pluginv1.Version{PluginId: v.PluginID, Version: v.Version, Integrity: v.Integrity, Review: reviewOf(v.Review),
		ReviewNote: v.ReviewNote, Permissions: m.Permissions, Events: m.Events, Network: m.Network, CreateTime: ts(v.CreatedAt)}
	for _, t := range m.Tools {
		out.Tools = append(out.Tools, toolOf(t))
	}
	for _, p := range m.Pages {
		out.Pages = append(out.Pages, &pluginv1.Page{Id: p.ID, Title: p.Title, Titles: p.Titles, File: p.File, Icon: p.Icon})
	}
	for _, c := range m.Credentials {
		out.Credentials = append(out.Credentials, &pluginv1.CredentialSpec{Name: c.Name, Label: c.Label, Kind: c.Kind, Required: c.Required, Env: c.Env})
	}
	if m.Runtime == plugin.ContentOnly {
		out.Files, out.HasScripts, out.Digest, out.ReleaseNote = filesOf(m.Files), m.HasScripts(), v.PackageDigest, m.ReleaseNote
		out.Publisher, out.SubmitTime, out.ReviewTime = publisherInfoOf(v.Publisher), ts(v.CreatedAt), ts(v.ReviewedAt)
		// The plugin has the icon, which would make up most of a list.
		bare := *m
		bare.Icon = ""
		m = &bare
	}
	if raw, err := json.Marshal(m); err == nil {
		out.ManifestJson = string(raw)
	}
	return out
}

func structOf(m map[string]any) *structpb.Struct {
	s, err := structpb.NewStruct(m)
	if err != nil {
		// values that do not fit protobuf, such as large integers, go through JSON
		raw, err := json.Marshal(m)
		if err != nil {
			return nil
		}
		s = &structpb.Struct{}
		if err := s.UnmarshalJSON(raw); err != nil {
			return nil
		}
	}
	return s
}

func installOf(i plugins.InstallInfo) *pluginv1.Install {
	in := i.Install
	scope := pluginv1.Scope_SCOPE_USER
	if in.Scope == plugin.OrgScope {
		scope = pluginv1.Scope_SCOPE_ORG
	}
	auth := pluginv1.AuthState_AUTH_STATE_NONE
	if i.Version.Manifest != nil && i.Version.Manifest.NeedsSignIn() {
		auth = pluginv1.AuthState_AUTH_STATE_REQUIRED
		if i.SignedIn {
			auth = pluginv1.AuthState_AUTH_STATE_SIGNED_IN
		}
	}
	return &pluginv1.Install{
		Id: in.ID(), AppId: in.App, Scope: scope, OwnerId: in.Owner, PluginId: in.PluginID, Version: in.Version, Enabled: in.Enabled,
		Options: structOf(in.Options), ToolPermissions: permissionsOf(in.Permissions), AgentsDefault: in.AgentsDefault, Agents: in.Agents,
		Credentials: i.Credentials, Auth: auth, Revision: in.Root.Version(), CreateTime: ts(in.CreatedAt), UpdateTime: ts(in.UpdatedAt),
		LatestVersion: i.Latest, UpdateAvailable: i.Update, UpdateAddsScripts: i.UpdateAddsScripts, Usable: i.Usable,
	}
}

func approvalStateOf(s plugin.ApprovalState) pluginv1.ApprovalState {
	switch s {
	case plugin.ApprovalPending, plugin.ApprovalRunning:
		return pluginv1.ApprovalState_APPROVAL_STATE_PENDING
	case plugin.ApprovalCancelled:
		return pluginv1.ApprovalState_APPROVAL_STATE_CANCELLED
	case plugin.ApprovalDenied:
		return pluginv1.ApprovalState_APPROVAL_STATE_DENIED
	case plugin.ApprovalDone:
		return pluginv1.ApprovalState_APPROVAL_STATE_DONE
	case plugin.ApprovalExpired:
		return pluginv1.ApprovalState_APPROVAL_STATE_EXPIRED
	case plugin.ApprovalFailed:
		return pluginv1.ApprovalState_APPROVAL_STATE_FAILED
	}
	return pluginv1.ApprovalState_APPROVAL_STATE_UNSPECIFIED
}

func approvalStateFrom(s pluginv1.ApprovalState) plugin.ApprovalState {
	switch s {
	case pluginv1.ApprovalState_APPROVAL_STATE_PENDING:
		return plugin.ApprovalPending
	case pluginv1.ApprovalState_APPROVAL_STATE_CANCELLED:
		return plugin.ApprovalCancelled
	case pluginv1.ApprovalState_APPROVAL_STATE_DENIED:
		return plugin.ApprovalDenied
	case pluginv1.ApprovalState_APPROVAL_STATE_DONE:
		return plugin.ApprovalDone
	case pluginv1.ApprovalState_APPROVAL_STATE_EXPIRED:
		return plugin.ApprovalExpired
	case pluginv1.ApprovalState_APPROVAL_STATE_FAILED:
		return plugin.ApprovalFailed
	}
	return ""
}

func approvalOf(a *plugin.Approval) *pluginv1.Approval {
	var call dock.Call
	_ = json.Unmarshal(a.Call, &call)
	return &pluginv1.Approval{
		Id: a.ID(), AppId: a.App, InstallId: a.InstallID, PluginId: a.PluginID, Tool: a.Tool, ArgumentsJson: string(call.Arguments),
		Digest: a.Digest, CallerId: a.Caller, OwnerId: a.Owner, State: approvalStateOf(a.State), Reason: a.Reason,
		ResultJson: string(a.Result), DecidedBy: a.DecidedBy, CreateTime: ts(a.CreatedAt), DecideTime: ts(a.DecidedAt), ExpireTime: ts(a.ExpiresAt),
	}
}

func approvalQuery(state pluginv1.ApprovalState, caller, cursor string, limit int32) (plugins.ApprovalQuery, error) {
	q := plugins.ApprovalQuery{State: approvalStateFrom(state), CallerID: caller, Cursor: cursor, Limit: int(limit)}
	if q.State == "" && state != pluginv1.ApprovalState_APPROVAL_STATE_UNSPECIFIED {
		return q, plugin.Invalid("state", "unknown approval state")
	}
	return q, nil
}

func approvalsOf(page plugins.ApprovalPage) *pluginv1.ListApprovalsResponse {
	out := &pluginv1.ListApprovalsResponse{NextCursor: page.Next, PaginationSupported: true}
	for _, a := range page.Items {
		out.Approvals = append(out.Approvals, approvalOf(a))
	}
	return out
}

func sourceOf(s plugin.Source) *pluginv1.Source {
	return &pluginv1.Source{Id: s.ID, Url: s.URL, NpmUrl: s.NPMURL, DistUrl: s.DistURL, Trusted: s.Trusted, SyncTime: ts(s.SyncedAt), SyncError: s.SyncError}
}

func appPluginOf(a plugin.AppPlugin) *pluginv1.AppPlugin {
	return &pluginv1.AppPlugin{AppId: a.App, PluginId: a.PluginID, Allowed: a.Allowed, PinnedVersion: a.Pinned, ToolPermissions: permissionsOf(a.Permissions)}
}

func resultOf(r *dock.Result) (*pluginv1.CallToolResponse, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.CallToolResponse{ResultJson: string(raw), IsError: r.IsError}
	for _, c := range r.Content {
		if c.Type == "text" {
			if out.Text != "" {
				out.Text += "\n"
			}
			out.Text += c.Text
		}
	}
	if len(r.Structured) > 0 {
		var m map[string]any
		if json.Unmarshal(r.Structured, &m) == nil {
			out.Structured = structOf(m)
		}
	}
	return out, nil
}
