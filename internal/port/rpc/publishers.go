package rpc

import (
	"context"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

// PublisherServer implements PublisherService, for users alone: the use cases
// refuse machines.
type PublisherServer struct {
	pluginv1.UnimplementedPublisherServiceServer
	Plugins *plugins.Service
	Auth    Auth
}

var _ pluginv1.PublisherServiceServer = (*PublisherServer)(nil)

func (s *PublisherServer) GetPublisher(ctx context.Context, _ *pluginv1.GetPublisherRequest) (*pluginv1.GetPublisherResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.Plugins.Publisher(ctx, c)
	if err != nil {
		return nil, err
	}
	m := settingsOf(p.Settings)
	return &pluginv1.GetPublisherResponse{Publisher: publisherOf(p.Publisher), SubmissionsOpen: m.GetSubmissionsOpen(), Limits: &pluginv1.PublisherLimits{
		MaxPackageBytes: m.GetMaxPackageBytes(), MaxPluginsPerPublisher: m.GetMaxPluginsPerPublisher(), MaxPendingPerPublisher: m.GetMaxPendingPerPublisher()}}, nil
}

func (s *PublisherServer) SavePublisher(ctx context.Context, r *pluginv1.SavePublisherRequest) (*pluginv1.Publisher, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.Plugins.SavePublisher(ctx, plugins.SavePublisherRequest{Caller: c, Name: r.GetName()})
	if err != nil {
		return nil, err
	}
	return publisherOf(p), nil
}

func (s *PublisherServer) ListSubmissions(ctx context.Context, _ *pluginv1.ListSubmissionsRequest) (*pluginv1.ListSubmissionsResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.Plugins.MySubmissions(ctx, c)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListSubmissionsResponse{}
	for _, p := range list {
		w := &pluginv1.Submission{Plugin: pluginOf(p.Plugin)}
		for _, v := range p.Versions {
			w.Versions = append(w.Versions, versionOf(v))
		}
		out.Submissions = append(out.Submissions, w)
	}
	return out, nil
}

func (s *PublisherServer) CheckSubmission(ctx context.Context, r *pluginv1.SubmitPluginRequest) (*pluginv1.CheckSubmissionResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.Plugins.CheckSubmission(ctx, c, submissionFrom(r))
	if err != nil {
		return nil, err
	}
	return &pluginv1.CheckSubmissionResponse{Findings: findingsOf(res.Findings), Files: filesOf(res.Files)}, nil
}

func (s *PublisherServer) SubmitPlugin(ctx context.Context, r *pluginv1.SubmitPluginRequest) (*pluginv1.SubmitPluginResponse, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.Plugins.Submit(ctx, plugins.SubmitRequest{Caller: c, Submission: submissionFrom(r)})
	if err != nil {
		return nil, err
	}
	return submittedOf(res), nil
}

func (s *PublisherServer) WithdrawSubmission(ctx context.Context, r *pluginv1.WithdrawSubmissionRequest) (*pluginv1.Version, error) {
	c, err := s.Auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.Plugins.Withdraw(ctx, plugins.WithdrawRequest{Caller: c, PluginID: r.GetPluginId(), Version: r.GetVersion()})
	if err != nil {
		return nil, err
	}
	return versionOf(v), nil
}

// market returns the admin of an app who made a call, by key or in the
// console.
func (s *AdminServer) market(ctx context.Context) (plugins.Admin, error) {
	k, err := s.Auth.Admin(ctx)
	return plugins.Admin{App: k.App, User: k.ConsoleUser, Key: k.Name}, err
}

func (s *AdminServer) ListAppSubmissions(ctx context.Context, r *pluginv1.ListAppSubmissionsRequest) (*pluginv1.ListAppSubmissionsResponse, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	review := reviewFrom(r.GetReview())
	if review == "" && r.GetReview() != pluginv1.Review_REVIEW_UNSPECIFIED {
		return nil, plugin.Invalid("review", "unknown review")
	}
	list, next, err := s.Plugins.Submissions(ctx, a.App, review, r.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListAppSubmissionsResponse{NextPageToken: next}
	for _, x := range list {
		out.Submissions = append(out.Submissions, appSubmissionOf(x))
	}
	return out, nil
}

func (s *AdminServer) GetAppSubmission(ctx context.Context, r *pluginv1.GetAppSubmissionRequest) (*pluginv1.AppSubmission, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	x, err := s.Plugins.Submission(ctx, a.App, r.GetPluginId(), r.GetVersion())
	if err != nil {
		return nil, err
	}
	return appSubmissionOf(x), nil
}

func (s *AdminServer) ReadSubmissionFile(ctx context.Context, r *pluginv1.ReadSubmissionFileRequest) (*pluginv1.ReadSubmissionFileResponse, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	f, data, err := s.Plugins.SubmissionFile(ctx, a.App, r.GetPluginId(), r.GetVersion(), r.GetPath())
	if err != nil {
		return nil, err
	}
	if f.Text() {
		return &pluginv1.ReadSubmissionFileResponse{Path: f.Path, Text: string(data)}, nil
	}
	return &pluginv1.ReadSubmissionFileResponse{Path: f.Path, Data: data}, nil
}

func (s *AdminServer) ReviewSubmission(ctx context.Context, r *pluginv1.ReviewSubmissionRequest) (*pluginv1.Version, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.Plugins.ReviewSubmission(ctx, plugins.ReviewSubmissionRequest{Admin: a, PluginID: r.GetPluginId(), Version: r.GetVersion(),
		Review: reviewFrom(r.GetReview()), Note: r.GetNote(), Digest: r.GetDigest(), Seen: reviewFrom(r.GetExpectedReview())})
	if err != nil {
		return nil, err
	}
	return versionOf(v), nil
}

func (s *AdminServer) PublishOfficial(ctx context.Context, r *pluginv1.PublishOfficialRequest) (*pluginv1.SubmitPluginResponse, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.Plugins.Submit(ctx, plugins.SubmitRequest{Admin: &a, PublisherName: r.GetPublisherName(), Submission: plugins.Submission{
		PluginID: r.GetPluginId(), Name: r.GetName(), Summary: r.GetSummary(), Icon: r.GetIcon(), Version: r.GetVersion(),
		ReleaseNote: r.GetReleaseNote(), Archive: r.GetArchive(), Files: filesFrom(r.GetFiles())}})
	if err != nil {
		return nil, err
	}
	return submittedOf(res), nil
}

func (s *AdminServer) ListPublishers(ctx context.Context, r *pluginv1.ListPublishersRequest) (*pluginv1.ListPublishersResponse, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	list, next, err := s.Plugins.Publishers(ctx, a.App, r.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListPublishersResponse{NextPageToken: next}
	for _, p := range list {
		out.Publishers = append(out.Publishers, publisherOf(p))
	}
	return out, nil
}

func (s *AdminServer) UpdatePublisher(ctx context.Context, r *pluginv1.UpdatePublisherRequest) (*pluginv1.Publisher, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.Plugins.UpdatePublisher(ctx, plugins.UpdatePublisherRequest{Admin: a, PublisherID: r.GetPublisherId(),
		Verified: r.Verified, Suspended: r.Suspended, Reason: r.GetReason(), Name: r.GetExpectedName()})
	if err != nil {
		return nil, err
	}
	return publisherOf(p), nil
}

func (s *AdminServer) SuspendPlugin(ctx context.Context, r *pluginv1.SuspendPluginRequest) (*pluginv1.Plugin, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.Plugins.SuspendPlugin(ctx, plugins.SuspendPluginRequest{Admin: a, PluginID: r.GetPluginId(), Suspended: r.GetSuspended(), Reason: r.GetReason()})
	if err != nil {
		return nil, err
	}
	return pluginOf(p), nil
}

func (s *AdminServer) ListReports(ctx context.Context, r *pluginv1.ListReportsRequest) (*pluginv1.ListReportsResponse, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	state, err := reportStateFrom(r.GetState())
	if err != nil {
		return nil, err
	}
	list, next, err := s.Plugins.Reports(ctx, a.App, state, r.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListReportsResponse{NextPageToken: next}
	for _, x := range list {
		out.Reports = append(out.Reports, reportOf(x))
	}
	return out, nil
}

func (s *AdminServer) ResolveReport(ctx context.Context, r *pluginv1.ResolveReportRequest) (*pluginv1.Report, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	x, err := s.Plugins.ResolveReport(ctx, plugins.ResolveReportRequest{Admin: a, ReportID: r.GetReportId(), Note: r.GetNote()})
	if err != nil {
		return nil, err
	}
	return reportOf(x), nil
}

func (s *AdminServer) GetMarketSettings(ctx context.Context, _ *pluginv1.GetMarketSettingsRequest) (*pluginv1.MarketSettings, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	m, err := s.Plugins.MarketSettings(ctx, a.App)
	if err != nil {
		return nil, err
	}
	return settingsOf(m), nil
}

func (s *AdminServer) SetMarketSettings(ctx context.Context, r *pluginv1.SetMarketSettingsRequest) (*pluginv1.MarketSettings, error) {
	a, err := s.market(ctx)
	if err != nil {
		return nil, err
	}
	m, err := s.Plugins.SetMarketSettings(ctx, plugins.SetMarketSettingsRequest{Admin: a, Settings: settingsFrom(r.GetSettings())})
	if err != nil {
		return nil, err
	}
	return settingsOf(m), nil
}
