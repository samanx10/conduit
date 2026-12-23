package approvals

// SetBeforeExecute runs f between an approval's commit and the execution's
// grant check, so a test can commit a revoke in exactly that gap.
func (s *Service) SetBeforeExecute(f func()) { s.beforeExecute = f }

// SetDuringExecute runs f after the call is marked executing and before the
// tool starts, so a test can stop the run there as a crash would.
func (s *Service) SetDuringExecute(f func()) { s.duringExecute = f }
