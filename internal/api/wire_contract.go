package api

import (
	"encoding/json"
	"reflect"
	"strings"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/curlexport"
	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/localmodel"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/settings"
	"github.com/gin-gonic/gin"
)

// WireContract describes transport shape, not business validation or execution.
// Tooling reflects the same types used by handlers; tests compare actual routes.
type WireContract struct {
	Method, Path    string
	Request         reflect.Type
	RequestOptional bool
	RequestLimit    int64
	Responses       map[int]reflect.Type
	Page, EmptyPage bool
	Idempotency     bool
	CommandKey      bool
	BatchKey        bool
	UploadOption    string
	Download        bool
	Events          reflect.Type
	CursorReplay    bool
	Queries         []string
}

func wireType[T any]() reflect.Type { return reflect.TypeFor[T]() }

// controlRoute owns both runtime binding and independently inspectable wire metadata.
type controlRoute struct {
	WireContract
	bind func(*Server) gin.HandlerFunc
}

// routeMethod delays receiver binding until the server registers its routes.
func routeMethod(fn func(*Server, *gin.Context)) func(*Server) gin.HandlerFunc {
	return func(s *Server) gin.HandlerFunc {
		return func(c *gin.Context) { fn(s, c) }
	}
}

// Registration preserves middleware while translating only path parameter syntax.
func (s *Server) registerControlRoutes(v1 *gin.RouterGroup) {
	for _, route := range controlRoutes() {
		parts := strings.Split(route.Path, "/")
		for i, part := range parts {
			if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
				parts[i] = ":" + part[1:len(part)-1]
			}
		}
		v1.Handle(route.Method, strings.Join(parts, "/"), route.bind(s))
	}
}

// ControlWireContracts returns owned metadata without constructing an application.
func ControlWireContracts() []WireContract {
	routes := controlRoutes()
	result := make([]WireContract, len(routes))
	for i, route := range routes {
		result[i] = route.WireContract
	}
	return result
}

// Each declaration binds a handler and describes its public transport shape.
func controlRoutes() []controlRoute {
	var routes []controlRoute
	add := func(method, path string, request, result reflect.Type, status int, bind func(*Server) gin.HandlerFunc) {
		routes = append(routes, controlRoute{WireContract: WireContract{Method: method, Path: path, Request: request,
			Responses: map[int]reflect.Type{status: result}}, bind: bind})
	}
	get := func(path string, result reflect.Type, bind func(*Server) gin.HandlerFunc) {
		add("GET", path, nil, result, 200, bind)
	}
	post := func(path string, request, result reflect.Type, status int, bind func(*Server) gin.HandlerFunc) {
		add("POST", path, request, result, status, bind)
	}
	page := func(path string, result reflect.Type, empty bool, bind func(*Server) gin.HandlerFunc) {
		get(path, reflect.SliceOf(result), bind)
		routes[len(routes)-1].Page, routes[len(routes)-1].EmptyPage = true, empty
	}

	// Autopilot receipts acknowledge commands; task state is observed separately.
	page("/autopilot/tasks", wireType[contract.AutopilotTask](), true, routeMethod((*Server).listAutopilotTasks))
	get("/autopilot/tasks/{id}", wireType[contract.AutopilotSnapshot](), routeMethod((*Server).getAutopilotTask))
	post("/autopilot/tasks", wireType[contract.AutopilotCreateRequest](), wireType[contract.AutopilotCommandResult](), 201, routeMethod((*Server).createAutopilotTask))
	routes[len(routes)-1].CommandKey = true
	routes[len(routes)-1].RequestLimit = maxAutopilotRequestBytes
	for _, command := range []struct {
		path    string
		request reflect.Type
		status  int
		handler func(*Server, *gin.Context)
	}{
		{"configure", wireType[contract.AutopilotConfigureRequest](), 202, (*Server).configureAutopilotTask},
		{"plan", nil, 202, (*Server).planAutopilotTask},
		{"start", wireType[contract.AutopilotStartRequest](), 202, (*Server).startAutopilotTask},
		{"stop", nil, 202, (*Server).stopAutopilotTask},
		{"messages", wireType[contract.AutopilotMessageRequest](), 202, (*Server).messageAutopilotTask},
		{"answers", wireType[contract.AutopilotAnswerRequest](), 202, (*Server).answerAutopilotTask},
	} {
		post("/autopilot/tasks/{id}/"+command.path, command.request, wireType[contract.AutopilotCommandResult](), command.status, routeMethod(command.handler))
		routes[len(routes)-1].CommandKey = true
		routes[len(routes)-1].RequestLimit = maxAutopilotRequestBytes
	}
	post("/autopilot/tasks/{id}/steps/{step}/continue", wireType[contract.AutopilotContinueRequest](), wireType[contract.AutopilotCommandResult](), 202, routeMethod((*Server).continueAutopilotStep))
	routes[len(routes)-1].CommandKey = true
	routes[len(routes)-1].RequestLimit = maxAutopilotRequestBytes
	post("/autopilot/tasks/{id}/resume", wireType[contract.AutopilotResumeRequest](), wireType[contract.AutopilotCommandResult](), 202, routeMethod((*Server).resumeAutopilotTask))
	routes[len(routes)-1].RequestLimit = maxAutopilotRequestBytes
	get("/autopilot/tasks/{id}/events", wireType[contract.AutopilotObservation](), routeMethod((*Server).getAutopilotEvents))
	routes[len(routes)-1].Queries = []string{"after"}
	get("/autopilot/tasks/{id}/stream", nil, routeMethod((*Server).streamAutopilotTask))
	routes[len(routes)-1].Queries = []string{"after"}
	routes[len(routes)-1].Events = wireType[contract.AutopilotObservation]()
	routes[len(routes)-1].CursorReplay = true
	get("/autopilot/tasks/{id}/reports/{report}", wireType[contract.TaskReport](), routeMethod((*Server).getAutopilotReport))
	get("/autopilot/tasks/{id}/reports/{report}/manifest", wireType[autopilotManifestView](), routeMethod((*Server).getAutopilotManifest))
	routes[len(routes)-1].Page = true
	get("/autopilot/tasks/{id}/reports/{report}/export", wireType[json.RawMessage](), routeMethod((*Server).exportAutopilotReport))
	get("/autopilot/tasks/{id}/attempts/{attempt}", wireType[contract.ReportAttempt](), routeMethod((*Server).getAutopilotAttempt))

	// HTTP campaign commands and observations retain distinct result contracts.
	post("/campaigns", wireType[createCampaignRequest](), wireType[operations.Operation](), 202, routeMethod((*Server).createCampaign))
	routes[len(routes)-1].Idempotency = true
	post("/campaigns/quick", wireType[quickCreateCampaignRequest](), wireType[operations.Operation](), 202, routeMethod((*Server).quickCreateCampaign))
	routes[len(routes)-1].Idempotency = true
	post("/campaigns/validate", wireType[model.CampaignConfig](), wireType[model.CampaignConfig](), 200, routeMethod((*Server).validateCampaignDraft))
	post("/campaigns/{id}", wireType[editCampaignRequest](), wireType[controlapi.CampaignView](), 200, routeMethod((*Server).editCampaign))
	post("/campaigns/{id}/recordings", wireType[addRecordingsRequest](), wireType[addedRecordingsView](), 200, routeMethod((*Server).addRecordingsToCampaign))
	page("/campaigns", wireType[controlapi.CampaignView](), true, routeMethod((*Server).listCampaigns))
	get("/campaigns/{id}", wireType[controlapi.CampaignView](), routeMethod((*Server).getCampaign))
	get("/campaigns/{id}/config", wireType[controlapi.CampaignConfigView](), routeMethod((*Server).getCampaignConfig))
	get("/campaigns/{id}/stats", wireType[model.CampaignStats](), routeMethod((*Server).getCampaignStats))
	get("/campaigns/{id}/visualization", wireType[visualizationView](), routeMethod((*Server).getCampaignVisualization))
	get("/campaigns/{id}/timeline", wireType[timelineView](), routeMethod((*Server).campaignTimeline))
	routes[len(routes)-1].Page = true
	page("/campaigns/{id}/runs", wireType[model.CampaignRun](), false, routeMethod((*Server).campaignRuns))
	get("/campaigns/{id}/runs/{run}", wireType[model.CampaignRun](), routeMethod((*Server).campaignRun))
	post("/campaigns/{id}/runs/{run}/repeat", nil, wireType[operations.Operation](), 202, routeMethod((*Server).repeatCampaignRun))
	routes[len(routes)-1].Idempotency = true
	add("DELETE", "/campaigns/{id}/runs/{run}/inputs", nil, nil, 204, routeMethod((*Server).deleteRunInputs))
	page("/campaigns/{id}/baselines", wireType[baselineView](), true, routeMethod((*Server).getCampaignBaselines))
	get("/campaigns/{id}/baselines/{key}", wireType[baselineView](), routeMethod((*Server).getCampaignBaseline))
	page("/campaigns/{id}/findings", wireType[model.Finding](), true, routeMethod((*Server).getCampaignFindings))
	get("/campaigns/{id}/analysis-progress", wireType[analysisProgressView](), routeMethod((*Server).campaignAnalysisProgress))
	get("/campaigns/{id}/stream", nil, routeMethod((*Server).streamCampaignStats))
	routes[len(routes)-1].Events = wireType[model.CampaignStats]()
	for _, action := range []string{"start", "stop"} {
		post("/campaigns/{id}/"+action, nil, wireType[operations.Operation](), 202, func(s *Server) gin.HandlerFunc {
			if action == "start" {
				return s.startCampaign
			}
			return s.stopCampaign
		})
		routes[len(routes)-1].Idempotency = action == "start"
		if action == "stop" {
			routes[len(routes)-1].Queries = []string{"run_id"}
		}
	}
	get("/operations/{id}", wireType[operations.Operation](), routeMethod((*Server).getOperation))

	// Imports, browsing and exports share the existing recording representations.
	post("/recordings/import", wireType[importRequest](), wireType[operations.ImportResult](), 201, routeMethod((*Server).importRecordings))
	for _, format := range []string{"har", "openapi"} {
		post("/recordings/import/"+format, nil, wireType[operations.ImportResult](), 201, func(s *Server) gin.HandlerFunc {
			if format == "har" {
				return s.importHAR
			}
			return s.importOpenAPI
		})
		option := "exclude_patterns"
		if format == "openapi" {
			option = "base_url"
		}
		routes[len(routes)-1].UploadOption = option
	}
	post("/recordings/import/proto", wireType[grpcschema.Input](), wireType[operations.ProtoImportResult](), 201, routeMethod((*Server).importProto))
	routes[len(routes)-1].Responses[200] = wireType[operations.ProtoImportResult]()
	page("/recordings", wireType[model.RecordingSession](), true, routeMethod((*Server).listRecordings))
	get("/recordings/{id}", wireType[model.RecordingSession](), routeMethod((*Server).getRecording))
	get("/recordings/{id}/entries", wireType[operations.RecordingEntryPage](), routeMethod((*Server).getRecordingEntries))
	routes[len(routes)-1].Page = true
	routes[len(routes)-1].Queries = []string{"max_body_bytes"}
	add("PATCH", "/recordings/{id}/kind", wireType[operations.RecordingKindInput](), wireType[model.RecordingSession](), 200, routeMethod((*Server).classifyRecording))
	get("/recordings/{id}/curl", wireType[curlexport.Export](), routeMethod((*Server).exportRecordingCURL))
	get("/recordings/tree", wireType[[]operations.RecordingOrigin](), routeMethod((*Server).getRecordingsTree))
	get("/recordings/tree/page", wireType[operations.RecordingTreePage](), routeMethod((*Server).getRecordingsTreePage))
	routes[len(routes)-1].Page = true
	get("/recordings/capture-status", wireType[model.CaptureStatus](), routeMethod((*Server).captureStatus))
	get("/recordings/export", wireType[exportResponse](), routeMethod((*Server).exportRecordings))
	add("DELETE", "/recordings/{id}", nil, nil, 204, routeMethod((*Server).deleteRecording))
	add("DELETE", "/recordings/by-prefix", nil, wireType[deletedRecordingsView](), 200, routeMethod((*Server).deleteRecordingsByPrefix))

	// Findings expose evidence, review history and explicit replay acceptance.
	page("/findings", wireType[model.Finding](), true, routeMethod((*Server).listFindings))
	get("/findings/{id}", wireType[model.Finding](), routeMethod((*Server).getFinding))
	page("/findings/{id}/occurrences", wireType[model.FindingOccurrence](), false, routeMethod((*Server).findingOccurrences))
	// Downloads preserve historical file bytes rather than upgrading their schema.
	get("/findings/{id}/artifact", wireType[json.RawMessage](), routeMethod((*Server).getFindingArtifact))
	get("/findings/{id}/evidence", wireType[model.FindingEvidence](), routeMethod((*Server).getFindingEvidence))
	get("/findings/{id}/curl", wireType[curlexport.Export](), routeMethod((*Server).exportFindingCURL))
	get("/findings/export", wireType[findingreport.Export](), routeMethod((*Server).exportFindings))
	post("/findings/{id}/reproduce", wireType[reproduceRequest](), wireType[reproductionAcceptedView](), 202, routeMethod((*Server).reproduceFinding))
	routes[len(routes)-1].RequestOptional = true
	post("/findings/{id}/analyze", nil, wireType[model.LLMAnalysis](), 200, routeMethod((*Server).analyzeFinding))
	get("/findings/{id}/features", wireType[model.FindingFeatures](), routeMethod((*Server).getFindingFeatures))
	post("/findings/{id}/reviews", wireType[operations.ReviewInput](), wireType[model.FindingReview](), 201, routeMethod((*Server).reviewFinding))
	page("/findings/{id}/reviews", wireType[model.FindingReview](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "id", s.learningOps.Reviews) })
	page("/findings/{id}/analyses", wireType[model.AnalysisRun](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "id", s.analysisOps.Analyses) })
	get("/findings/{id}/analyses/{analysis_id}", wireType[model.AnalysisRun](), routeMethod((*Server).getFindingAnalysis))

	// LLM acceptance and durable histories remain readable with providers disabled.
	post("/campaigns/{id}/analyze", wireType[model.AnalysisBatchInput](), wireType[model.AnalysisJob](), 202, routeMethod((*Server).analyzeCampaign))
	routes[len(routes)-1].RequestOptional = true
	page("/campaigns/{id}/analysis-jobs", wireType[model.AnalysisJob](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "id", s.analysisOps.BatchJobs) })
	get("/analysis-jobs/{job_id}", wireType[model.AnalysisJob](), routeMethod((*Server).getAnalysisJob))
	page("/analysis-jobs/{job_id}/items", wireType[model.AnalysisJobItem](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "job_id", s.analysisOps.BatchJobItems) })
	post("/analysis-jobs/{job_id}/cancel", nil, wireType[model.AnalysisJob](), 200, routeMethod((*Server).cancelAnalysisJob))
	post("/analysis-jobs/{job_id}/retry", nil, wireType[model.AnalysisJob](), 202, routeMethod((*Server).retryAnalysisJob))
	post("/campaigns/{id}/llm-reports", wireType[model.LLMReportInput](), wireType[model.LLMReport](), 202, routeMethod((*Server).startLLMReport))
	page("/campaigns/{id}/llm-reports", wireType[model.LLMReport](), true, routeMethod((*Server).listLLMReports))
	get("/llm-reports/{report_id}", wireType[model.LLMReport](), routeMethod((*Server).getLLMReport))
	post("/llm-reports/{report_id}/cancel", nil, wireType[model.LLMReport](), 200, routeMethod((*Server).cancelLLMReport))
	get("/llm/backends", wireType[llmBackendsView](), routeMethod((*Server).llmBackends))

	// Paused ML capabilities keep their existing contracts and persisted history.
	get("/ml/capabilities", wireType[model.MLCapabilities](), routeMethod((*Server).mlCapabilities))
	page("/campaigns/{id}/dataset", wireType[model.DatasetExample](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "id", s.learningOps.Dataset) })
	post("/campaigns/{id}/ml-triage/models", wireType[model.MLTriageTrainingInput](), wireType[model.MLTriageModelRecord](), 201, routeMethod((*Server).trainMLTriage))
	page("/campaigns/{id}/ml-triage/models", wireType[model.MLTriageModelRecord](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "id", s.learningOps.MLTriageModels) })
	get("/ml-triage/models/{model_id}", wireType[model.MLTriageModelRecord](), routeMethod((*Server).getMLTriageModel))
	post("/campaigns/{id}/ml-triage/runs", wireType[model.MLTriageRunInput](), wireType[model.MLTriageRun](), 201, routeMethod((*Server).runMLTriage))
	page("/campaigns/{id}/ml-triage/runs", wireType[model.MLTriageRun](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "id", s.learningOps.MLTriageRuns) })
	get("/ml-triage/runs/{run_id}", wireType[model.MLTriageRun](), routeMethod((*Server).getMLTriageRun))
	page("/ml-triage/runs/{run_id}/items", wireType[model.MLTriageRunItem](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "run_id", s.learningOps.MLTriageRunItems) })
	post("/campaigns/{id}/response-clusters", wireType[responseClusterRequest](), wireType[model.ResponseClusterRun](), 201, routeMethod((*Server).clusterResponses))
	routes[len(routes)-1].RequestOptional = true
	page("/campaigns/{id}/response-clusters", wireType[model.ResponseClusterRun](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "id", s.learningOps.ResponseClusterRuns) })
	get("/response-clusters/{run_id}", wireType[model.ResponseClusterRun](), routeMethod((*Server).getResponseCluster))
	page("/response-clusters/{run_id}/items", wireType[model.ResponseClusterItem](), true, func(s *Server) gin.HandlerFunc { return operationPage(s, "run_id", s.learningOps.ResponseClusterItems) })

	// Native gRPC preview types never expose private protobuf evidence implicitly.
	get("/grpc/schemas/{id}", wireType[operations.GRPCSchemaView](), routeMethod((*Server).getGRPCSchema))
	routes[len(routes)-1].Page = true
	post("/grpc/replay", wireType[operations.GRPCReplayAction](), wireType[operations.Operation](), 202, routeMethod((*Server).replayGRPC))
	post("/grpc/discover", wireType[operations.GRPCDiscoveryAction](), wireType[operations.Operation](), 202, (*Server).grpcDiscoveryHandler)
	post("/grpc/campaigns", wireType[operations.GRPCCampaignAction](), wireType[operations.Operation](), 202, (*Server).grpcStartHandler)
	post("/grpc/campaigns/{id}/stop", wireType[operations.GRPCStopAction](), wireType[operations.Operation](), 202, (*Server).grpcStopHandler)
	post("/grpc/findings/{id}/reproduce", wireType[operations.GRPCIDAction](), wireType[operations.Operation](), 202, (*Server).grpcReproduceHandler)
	post("/grpc/recordings/{id}/replay", wireType[operations.GRPCRecordingAction](), wireType[operations.Operation](), 202, (*Server).grpcReplayRecordingHandler)
	for _, item := range []struct {
		kind       string
		view, page reflect.Type
	}{
		{"campaigns", wireType[model.GRPCCampaign](), wireType[operations.GRPCListView[model.GRPCCampaign]]()},
		{"recordings", wireType[operations.GRPCRecordingView](), wireType[operations.GRPCListView[operations.GRPCRecordingView]]()},
		{"findings", wireType[operations.GRPCFindingView](), wireType[operations.GRPCListView[operations.GRPCFindingView]]()},
	} {
		get("/grpc/"+item.kind+"/{id}", item.view, func(s *Server) gin.HandlerFunc { return s.grpcObjectHandler(strings.TrimSuffix(item.kind, "s")) })
		get("/grpc/"+item.kind, item.page, func(s *Server) gin.HandlerFunc { return s.grpcListHandler(strings.TrimSuffix(item.kind, "s")) })
		routes[len(routes)-1].Page = true
		if item.kind != "campaigns" {
			get("/grpc/"+item.kind+"/{id}/detail", wireType[operations.GRPCDetailView](), func(s *Server) gin.HandlerFunc { return s.grpcDetailHandler(strings.TrimSuffix(item.kind, "s")) })
		}
	}

	// Downloads declare their actual media types rather than a JSON export envelope.
	for _, protocol := range []string{"", "/grpc"} {
		document := wireType[findingreport.CampaignDocument]()
		if protocol != "" {
			document = wireType[findingreport.GRPCCampaignDocument]()
		}
		for _, method := range []string{"GET", "POST"} {
			var request reflect.Type
			if method == "POST" {
				request = wireType[findingreport.CampaignOptions]()
			}
			add(method, protocol+"/campaigns/{id}/report", request, document, 200, func(s *Server) gin.HandlerFunc {
				if protocol == "" {
					return s.exportCampaignReport
				}
				return s.exportGRPCCampaignReport
			})
			routes[len(routes)-1].Download = true
		}
	}
	// Manual capture keeps process identities separate from crawler jobs.
	get("/traffic/activity", wireType[[]model.TrafficActivity](), routeMethod((*Server).trafficActivity))
	get("/browser-capture/availability", wireType[model.BrowserAvailability](), routeMethod((*Server).browserCaptureAvailability))
	post("/browser-capture/sessions", wireType[model.BrowserCaptureConfig](), wireType[model.BrowserCaptureSession](), 202, routeMethod((*Server).startBrowserCapture))
	routes[len(routes)-1].RequestLimit = 64 << 10
	get("/browser-capture/sessions", wireType[model.BrowserCaptureSessionsPage](), routeMethod((*Server).listBrowserCaptures))
	routes[len(routes)-1].Page = true
	get("/browser-capture/sessions/{id}", wireType[model.BrowserCaptureSession](), routeMethod((*Server).getBrowserCapture))
	post("/browser-capture/sessions/{id}/stop", nil, wireType[model.BrowserCaptureSession](), 202, routeMethod((*Server).stopBrowserCapture))
	get("/browser-capture/sessions/{id}/recordings", wireType[model.BrowserCaptureRecordingsPage](), routeMethod((*Server).browserCaptureRecordings))
	routes[len(routes)-1].Page = true
	post("/crawl", wireType[model.CrawlConfig](), wireType[operations.Operation](), 202, routeMethod((*Server).startCrawl))
	get("/crawl/{id}/status", wireType[model.CrawlJob](), routeMethod((*Server).getCrawlStatus))
	post("/crawl/{id}/stop", nil, wireType[model.CrawlJob](), 200, routeMethod((*Server).stopCrawl))
	get("/config", wireType[settings.View](), routeMethod((*Server).getConfig))
	get("/config/runtime", wireType[settings.RuntimeView](), routeMethod((*Server).getRuntimeConfig))
	get("/local-model", wireType[localmodel.Status](), routeMethod((*Server).localModelStatus))
	routes[len(routes)-1].Queries = []string{"purpose"}
	post("/local-model/prepare", wireType[localmodel.SetupRequest](), wireType[localmodel.Status](), 202, routeMethod((*Server).prepareLocalModel))
	routes[len(routes)-1].Queries = []string{"purpose"}
	post("/local-model/cancel", nil, wireType[localmodel.Status](), 200, routeMethod((*Server).cancelLocalModel))
	routes[len(routes)-1].Queries = []string{"purpose"}
	post("/local-model/unload", nil, wireType[localmodel.Status](), 200, routeMethod((*Server).unloadLocalModel))
	routes[len(routes)-1].Queries = []string{"purpose"}
	add("PUT", "/config", wireType[settings.Update](), wireType[messageView](), 200, routeMethod((*Server).updateConfig))
	get("/dashboard/summary", wireType[dashboardView](), routeMethod((*Server).dashboardSummary))
	get("/catalog/mutations", wireType[mutationCatalogView](), routeMethod((*Server).mutationCatalog))
	// Limits describe the accepted envelope in bytes, independently of JSON shape.
	for i := range routes {
		r := &routes[i]
		if r.Request != nil && r.RequestLimit == 0 {
			r.RequestLimit = maxJSONRequestBytes
		}
		switch {
		case r.UploadOption != "":
			r.RequestLimit = maxImportUploadBytes
		case r.Path == "/recordings/import":
			r.RequestLimit = maxImportBytes
		case r.Path == "/recordings/{id}/kind":
			r.RequestLimit = 4096
		case r.Path == "/recordings/import/proto":
			r.RequestLimit = grpcschema.MaxJSONBytes
		case r.Method == "POST" && strings.HasPrefix(r.Path, "/grpc/") && !r.Download:
			r.RequestLimit = operations.MaxGRPCReplayInputBytes
		case r.Path == "/crawl":
			r.RequestLimit, r.Idempotency = 12<<20, true
		case r.Path == "/campaigns/{id}/analyze":
			r.RequestLimit, r.BatchKey = 512<<10, true
		case r.Path == "/analysis-jobs/{job_id}/retry":
			r.BatchKey = true
		case r.Method == "POST" && r.Path == "/campaigns/{id}/llm-reports":
			r.RequestLimit, r.BatchKey = 16<<10, true
		case r.Method == "POST" && (strings.Contains(r.Path, "/ml-triage/") || strings.HasSuffix(r.Path, "/response-clusters")):
			r.RequestLimit = 16 << 10
		case r.Method == "POST" && r.Path == "/findings/{id}/reviews":
			r.RequestLimit = 8192
		case r.Method == "POST" && r.Download:
			r.RequestLimit = 8 << 10
		}
		if r.Method != "GET" && r.Method != "DELETE" {
			continue
		}
		switch r.Path {
		case "/campaigns":
			r.Queries = []string{"status"}
		case "/recordings", "/recordings/export":
			r.Queries = []string{"scheme", "host", "port", "path_prefix"}
		case "/recordings/{id}":
			r.Queries = []string{"include_entries", "max_body_bytes"}
		case "/recordings/by-prefix":
			r.Queries = []string{"scheme", "host", "port", "path_prefix"}
		case "/findings", "/campaigns/{id}/findings", "/findings/export":
			r.Queries = []string{"campaign_id", "type", "status", "since", "severity", "review_label", "review_priority"}
			if r.Path == "/findings/export" {
				r.Page = true
				r.Queries = append(r.Queries, "format")
			}
		}
		if strings.HasSuffix(r.Path, "/curl") {
			r.Queries = []string{"request_id", "exchange_index"}
		}
		if strings.HasPrefix(r.Path, "/grpc/") && strings.HasSuffix(r.Path, "/detail") {
			r.Queries = []string{"raw"}
		} else if strings.HasPrefix(r.Path, "/grpc/") && r.Page && r.Path != "/grpc/schemas/{id}" {
			r.Queries = []string{"campaign_id"}
		}
		if r.Download {
			r.Queries = []string{"format", "preset", "sections", "artifact_mode", "title", "author"}
		}
	}
	return routes
}

// Error responses have a shared shape, including optional validation details.
func ControlErrorType() reflect.Type { return wireType[errorView]() }
