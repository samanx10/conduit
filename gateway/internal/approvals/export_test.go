package approvals

// SetBeforeExecute runs f between an approval's commit and the execution's
// grant check, so a test can commit a revoke in exactly that gap.
func (s *Service) SetBeforeExecute(f func()) { s.beforeExecute = f }
