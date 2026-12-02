package cli

import (
	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilotadapter"
	"ffuuzz/internal/operations"
)

func autopilotReportCapturePorts(service *autopilot.TaskService, ops *operations.Service, runs autopilotadapter.ReportRunReader, findings contract.RunFindingReader) (autopilot.ReportCapturePorts, error) {
	if service == nil || ops == nil || ops.FindingService == nil {
		return autopilot.ReportCapturePorts{}, contract.ErrInvalid
	}
	return autopilotadapter.NewReportCapturePorts(runs, findings, ops)
}

func autopilotReporterPorts(service *autopilot.TaskService) (autopilot.RolePorts, error) {
	host, err := autopilot.NewReporterHost(service)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	return autopilot.RolePorts{Prepare: host.Prepare, Tools: host.Tools, ValidateResult: host.ValidateResult, Cleanup: host.Cleanup}, nil
}
