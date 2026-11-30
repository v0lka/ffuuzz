package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"github.com/gin-gonic/gin"
)

// AutopilotWorkspace is the application capability retained by the REST adapter.
// It deliberately exposes neither the private task document nor execution ports.
type AutopilotWorkspace interface {
	List(context.Context, int, int) ([]contract.AutopilotTask, error)
	Get(context.Context, string) (*contract.AutopilotSnapshot, error)
	Observe(context.Context, string, int64) (*contract.AutopilotObservation, error)
	Create(context.Context, string, contract.AutopilotCreateRequest) (contract.AutopilotCommandResult, error)
	Configure(context.Context, string, string, contract.AutopilotConfigureRequest) (contract.AutopilotCommandResult, error)
	Plan(context.Context, string, string) (contract.AutopilotCommandResult, error)
	Start(context.Context, string, string, contract.AutopilotStartRequest) (contract.AutopilotCommandResult, error)
	Resume(context.Context, string, contract.AutopilotResumeRequest) (contract.AutopilotCommandResult, error)
	Stop(context.Context, string, string) (contract.AutopilotCommandResult, error)
	Message(context.Context, string, string, contract.AutopilotMessageRequest) (contract.AutopilotCommandResult, error)
	Answer(context.Context, string, string, contract.AutopilotAnswerRequest) (contract.AutopilotCommandResult, error)
	Continue(context.Context, string, string, string, contract.AutopilotContinueRequest) (contract.AutopilotCommandResult, error)
	Report(context.Context, string, string) (*contract.TaskReport, error)
	Manifest(context.Context, string, string, int, int) ([]contract.ReportFinding, int, error)
	Export(context.Context, string, string) ([]byte, error)
	Attempt(context.Context, string, string) (*contract.ReportAttempt, error)
}

func (s *Server) requireAutopilot(c *gin.Context) bool {
	if s.autopilot == nil {
		errorResponse(c, http.StatusServiceUnavailable, "AUTOPILOT_UNAVAILABLE", "autopilot is unavailable")
		return false
	}
	return true
}

func (s *Server) autopilotResponse(c *gin.Context, status int, value any, err error) {
	if err != nil {
		s.autopilotError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	if result, ok := value.(contract.AutopilotCommandResult); ok && result.Accepted {
		id := c.Param("id")
		if result.Receipt != nil {
			id = result.Receipt.TaskID
		}
		if id != "" {
			c.Header("Location", "/api/v1/autopilot/tasks/"+id)
		}
	}
	c.JSON(status, value)
}

// Public error categories are finite. Storage, transport and model errors never
// become response text, even if a capability accidentally returns a raw error.
func (s *Server) autopilotError(c *gin.Context, err error) {
	status, code, message := http.StatusInternalServerError, "AUTOPILOT_FAILED", "autopilot operation could not be completed"
	for _, item := range []struct {
		err     error
		status  int
		code    string
		message string
	}{
		{contract.ErrNotFound, 404, "NOT_FOUND", "autopilot resource not found"},
		{contract.ErrInvalid, 400, "INVALID_REQUEST", "invalid autopilot request"},
		{contract.ErrPermission, 403, "PERMISSION_DENIED", "autopilot permission denied"},
		{contract.ErrConflict, 409, "CONFLICT", "autopilot task or command has changed"},
		{contract.ErrStopped, 409, "TASK_STOPPED", "autopilot task is stopping or stopped"},
		{plannersdk.ErrWaitingUser, 409, "WAITING_USER", "autopilot is waiting for an answer"},
		{contract.ErrBudget, 409, "BUDGET_EXHAUSTED", "autopilot task budget exhausted"},
		{contract.ErrLimit, 429, "AUTOPILOT_LIMIT", "autopilot retained state limit reached"},
		{contract.ErrRoleResult, 502, "INVALID_ROLE_RESULT", "autopilot role returned an invalid result"},
		{contract.ErrRoleUnavailable, 503, "ROLE_UNAVAILABLE", "autopilot role is unavailable"},
		{contract.ErrExecutionInputsUnavailable, 409, "INPUTS_UNAVAILABLE", "autopilot execution inputs are unavailable"},
		{contract.ErrClosed, 503, "AUTOPILOT_UNAVAILABLE", "autopilot is unavailable"},
		{contract.ErrOwnership, 503, "OWNERSHIP_LOST", "autopilot runtime ownership lost"},
		{contract.ErrInterrupted, 503, "OUTCOME_UNKNOWN", "autopilot outcome requires observation"},
		{context.DeadlineExceeded, 504, "TIMEOUT", "autopilot observation timed out"},
		{context.Canceled, 499, "CANCELED", "autopilot observation was canceled"},
	} {
		if errors.Is(err, item.err) {
			status, code, message = item.status, item.code, item.message
			break
		}
	}
	errorResponse(c, status, code, message)
}

func (s *Server) listAutopilotTasks(c *gin.Context) {
	if !s.requireAutopilot(c) {
		return
	}
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	rows, err := s.autopilot.List(c.Request.Context(), limit, offset)
	if err != nil {
		s.autopilotError(c, err)
		return
	}
	listResponse(c, rows)
}

func (s *Server) getAutopilotTask(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok || !s.requireAutopilot(c) {
		return
	}
	result, err := s.autopilot.Get(c.Request.Context(), id)
	s.autopilotResponse(c, http.StatusOK, result, err)
}

func (s *Server) createAutopilotTask(c *gin.Context) {
	if !s.requireAutopilot(c) {
		return
	}
	key, ok := autopilotRequestKey(c)
	if !ok {
		return
	}
	var req contract.AutopilotCreateRequest
	if !bindAutopilotJSON(c, &req) {
		return
	}
	result, err := s.autopilot.Create(c.Request.Context(), key, req)
	s.autopilotResponse(c, http.StatusCreated, result, err)
}

func autopilotCommand(c *gin.Context, s *Server) (string, string, bool) {
	id, ok := requireUUIDParam(c, "id")
	if !ok || !s.requireAutopilot(c) {
		return "", "", false
	}
	key, ok := autopilotRequestKey(c)
	return id, key, ok
}

func (s *Server) configureAutopilotTask(c *gin.Context) {
	id, key, ok := autopilotCommand(c, s)
	if !ok {
		return
	}
	var req contract.AutopilotConfigureRequest
	if !bindAutopilotJSON(c, &req) {
		return
	}
	result, err := s.autopilot.Configure(c.Request.Context(), id, key, req)
	s.autopilotResponse(c, http.StatusAccepted, result, err)
}

func (s *Server) planAutopilotTask(c *gin.Context) {
	id, key, ok := autopilotCommand(c, s)
	if !ok || !autopilotEmptyBody(c) {
		return
	}
	result, err := s.autopilot.Plan(c.Request.Context(), id, key)
	s.autopilotResponse(c, http.StatusAccepted, result, err)
}

func (s *Server) startAutopilotTask(c *gin.Context) {
	id, key, ok := autopilotCommand(c, s)
	if !ok {
		return
	}
	var req contract.AutopilotStartRequest
	if !bindAutopilotJSON(c, &req) {
		return
	}
	result, err := s.autopilot.Start(c.Request.Context(), id, key, req)
	s.autopilotResponse(c, http.StatusAccepted, result, err)
}

func (s *Server) stopAutopilotTask(c *gin.Context) {
	id, key, ok := autopilotCommand(c, s)
	if !ok || !autopilotEmptyBody(c) {
		return
	}
	result, err := s.autopilot.Stop(c.Request.Context(), id, key)
	s.autopilotResponse(c, http.StatusAccepted, result, err)
}

// Recovery addresses an existing approval and runtime generation, not a new key.
func (s *Server) resumeAutopilotTask(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok || !s.requireAutopilot(c) {
		return
	}
	var req contract.AutopilotResumeRequest
	if !bindAutopilotJSON(c, &req) {
		return
	}
	result, err := s.autopilot.Resume(c.Request.Context(), id, req)
	s.autopilotResponse(c, http.StatusAccepted, result, err)
}

func (s *Server) messageAutopilotTask(c *gin.Context) {
	id, key, ok := autopilotCommand(c, s)
	if !ok {
		return
	}
	var req contract.AutopilotMessageRequest
	if !bindAutopilotJSON(c, &req) {
		return
	}
	result, err := s.autopilot.Message(c.Request.Context(), id, key, req)
	s.autopilotResponse(c, http.StatusAccepted, result, err)
}

func (s *Server) answerAutopilotTask(c *gin.Context) {
	id, key, ok := autopilotCommand(c, s)
	if !ok {
		return
	}
	var req contract.AutopilotAnswerRequest
	if !bindAutopilotJSON(c, &req) {
		return
	}
	result, err := s.autopilot.Answer(c.Request.Context(), id, key, req)
	s.autopilotResponse(c, http.StatusAccepted, result, err)
}

func (s *Server) continueAutopilotStep(c *gin.Context) {
	id, key, ok := autopilotCommand(c, s)
	if !ok {
		return
	}
	step, ok := requireUUIDParam(c, "step")
	if !ok {
		return
	}
	var req contract.AutopilotContinueRequest
	if !bindAutopilotJSON(c, &req) {
		return
	}
	result, err := s.autopilot.Continue(c.Request.Context(), id, step, key, req)
	s.autopilotResponse(c, http.StatusAccepted, result, err)
}

func (s *Server) getAutopilotEvents(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok || !s.requireAutopilot(c) {
		return
	}
	after, ok := autopilotCursor(c, false)
	if !ok {
		return
	}
	result, err := s.autopilot.Observe(c.Request.Context(), id, after)
	s.autopilotResponse(c, http.StatusOK, result, err)
}

func autopilotReportIDs(c *gin.Context, s *Server) (string, string, bool) {
	id, ok := requireUUIDParam(c, "id")
	if !ok || !s.requireAutopilot(c) {
		return "", "", false
	}
	report, ok := requireUUIDParam(c, "report")
	return id, report, ok
}

func (s *Server) getAutopilotReport(c *gin.Context) {
	id, report, ok := autopilotReportIDs(c, s)
	if !ok {
		return
	}
	result, err := s.autopilot.Report(c.Request.Context(), id, report)
	s.autopilotResponse(c, http.StatusOK, result, err)
}

type autopilotManifestView struct {
	Findings []contract.ReportFinding `json:"findings"`
	Total    int                      `json:"total"`
	Limit    int                      `json:"limit"`
	Offset   int                      `json:"offset"`
}

func (s *Server) getAutopilotManifest(c *gin.Context) {
	id, report, ok := autopilotReportIDs(c, s)
	if !ok {
		return
	}
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	rows, total, err := s.autopilot.Manifest(c.Request.Context(), id, report, limit, offset)
	if rows == nil {
		rows = []contract.ReportFinding{}
	}
	s.autopilotResponse(c, http.StatusOK, autopilotManifestView{Findings: rows, Total: total, Limit: limit, Offset: offset}, err)
}

func (s *Server) exportAutopilotReport(c *gin.Context) {
	id, report, ok := autopilotReportIDs(c, s)
	if !ok {
		return
	}
	data, err := s.autopilot.Export(c.Request.Context(), id, report)
	if err != nil {
		s.autopilotError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="autopilot-%s-%s.json"`, id, report))
	c.Data(http.StatusOK, "application/json; charset=utf-8", data)
}

func (s *Server) getAutopilotAttempt(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok || !s.requireAutopilot(c) {
		return
	}
	attempt, ok := requireUUIDParam(c, "attempt")
	if !ok {
		return
	}
	result, err := s.autopilot.Attempt(c.Request.Context(), id, attempt)
	s.autopilotResponse(c, http.StatusOK, result, err)
}
