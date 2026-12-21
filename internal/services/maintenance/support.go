package maintenance

import (
	"fmt"
	"time"
)

func nowUTC() time.Time { return time.Now().UTC() }

// jobBusyError reports a manual trigger overlapping a running job.
type jobBusyError struct {
	providerID string
	job        string
}

func (e *jobBusyError) Error() string {
	return fmt.Sprintf("job %q for provider %q is already running", e.job, e.providerID)
}
