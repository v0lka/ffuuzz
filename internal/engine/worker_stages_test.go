package engine

// Test helpers address the stage responsible for the assertion, without widening Worker.
func (w *Worker) processorForTest() *findingProcessor  { return w.verifier.hits.(*findingProcessor) }
func (w *Worker) evidenceForTest() *caseEvidenceWriter { return w.processorForTest().evidence }
