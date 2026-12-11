package domain

// WorkflowCombination is an exact reviewed input snapshot for combining a plan.
type WorkflowCombination struct {
	ProjectID      string
	PlanRevision   int
	PlanDigest     string
	BaseCommit     string
	ChecksResolved WorkflowChecks
	Inputs         []WorkflowCombinationInput
}

type WorkflowCombinationInput struct {
	Delivery       WorkflowDelivery
	ReviewRunID    string
	WritePaths     []string
	ChecksResolved WorkflowChecks
}
