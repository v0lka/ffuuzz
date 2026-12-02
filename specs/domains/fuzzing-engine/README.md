# Fuzzing engine

A campaign command starts a run over a sealed set of recorded inputs. The run scheduler assigns cases to a bounded worker pool. Workers mutate and replay requests, evaluate responses and publish findings with their evidence. Reproduction uses retained evidence through its own job workflow.

| Component | Responsibility |
|---|---|
| [Engine](engine.md) | Run preparation, execution, finalization and reproduction. |
| [Corpus](corpus.md) | Frozen recording selection, input identity and baseline metadata. |
| [Scheduler](../../../internal/engine/run_scheduler.go) | Session or targeted case selection. Targeted scheduling uses the endpoint planner. Session selection uses seed feedback weights. |
| [Mutations](mutate.md) | Request and sequence operators, prepared resources and mutation evidence. |
| [Replay](replayer.md) | HTTP execution, session state and response bounds. |
| [Detection](../anomaly-detection.md) and [triage](../triage.md) | Candidate detection, controlled confirmation and minimization. |

See [data flow and ownership](../../architecture/data-flow.md) for the connection to the application, storage and transport layers.
