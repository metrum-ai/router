// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

type assistantOperationClass string

const (
	assistantRead     assistantOperationClass = "read"
	assistantPropose  assistantOperationClass = "propose"
	assistantExcluded assistantOperationClass = "excluded"
)

type assistantOperationPolicy struct {
	Class       assistantOperationClass
	Reason      string
	Destructive bool // Confirmation requires typed input.
}

var (
	keyWorkflow       = assistantOperationPolicy{Class: assistantExcluded, Reason: "Admin key management uses its dedicated credential workflow."}
	dedicatedWorkflow = assistantOperationPolicy{Class: assistantExcluded, Reason: "Requires a dedicated administrative workflow."}
	sensitiveData     = assistantOperationPolicy{Class: assistantExcluded, Reason: "Response may contain sensitive administrative data."}
	bulkExport        = assistantOperationPolicy{Class: assistantExcluded, Reason: "Bulk export is outside the assistant surface."}
	typedProposal     = assistantOperationPolicy{Class: assistantPropose, Reason: "Requires human confirmation through the operation handler.", Destructive: true}
	confirmedProposal = assistantOperationPolicy{Class: assistantPropose, Reason: "Requires human confirmation through the operation handler."}
	scopedRead        = assistantOperationPolicy{Class: assistantRead, Reason: "Scoped report or configuration read."}
)

// Explicit IDs keep new operations unavailable until their policy is reviewed.
var assistantOperationPolicies = map[string]assistantOperationPolicy{
	"issueAdminKey":                       keyWorkflow,
	"listAdminKeys":                       keyWorkflow,
	"getAdminKey":                         keyWorkflow,
	"rotateAdminKey":                      keyWorkflow,
	"revokeAdminKey":                      keyWorkflow,
	"containCallerWebhook":                dedicatedWorkflow,
	"diffConfig":                          sensitiveData,
	"exportAdminAudit":                    bulkExport,
	"exportAdminReportMarkdown":           bulkExport,
	"exportAdminSecurityCSV":              bulkExport,
	"exportAdminSecurityIncidentJSON":     bulkExport,
	"exportAdminSecurityIncidentMarkdown": bulkExport,
	"exportCFOReportCSV":                  bulkExport,
	"exportCFOReportMarkdown":             bulkExport,
	"exportTrainingData":                  bulkExport,
	"getAdminOperation":                   sensitiveData,
	"getAdminReportRequestEvidence":       sensitiveData,
	"getConfigSet":                        sensitiveData,
	"getControlPlaneBackup":               sensitiveData,
	"applyQuotaDefaultsMigration":         dedicatedWorkflow,
	"planQuotaDefaultsMigration":          dedicatedWorkflow,
	"importConfigSet":                     dedicatedWorkflow,
	"putProvider":                         confirmedProposal,
	"registerAdminClientCredential":       dedicatedWorkflow,
	"resolveToolApproval":                 dedicatedWorkflow,
	"startControlPlaneRestore":            dedicatedWorkflow,
	"activateConfigSet":                   typedProposal,
	"activatePolicySet":                   typedProposal,
	"addConfigGroupTarget":                confirmedProposal,
	"bulkConfigGroupTargets":              confirmedProposal,
	"containCaller":                       confirmedProposal,
	"createAdminClient":                   confirmedProposal,
	"createPolicyRoleMembership":          confirmedProposal,
	"createPolicyRule":                    confirmedProposal,
	"createPolicySet":                     confirmedProposal,
	"deleteAdminAuditEvent":               typedProposal,
	"deleteAdminClient":                   typedProposal,
	"deleteCaller":                        typedProposal,
	"deleteConfigGroup":                   typedProposal,
	"deleteContentCapture":                typedProposal,
	"deletePolicyRoleMembership":          typedProposal,
	"deletePolicyRule":                    typedProposal,
	"deletePolicySet":                     typedProposal,
	"deleteProject":                       typedProposal,
	"deleteProjectEnvironment":            typedProposal,
	"deleteProjectMembership":             typedProposal,
	"deleteProjectEnvironmentMembership":  typedProposal,
	"disableAdminClient":                  confirmedProposal,
	"disableProvider":                     confirmedProposal,
	"enableAdminClient":                   confirmedProposal,
	"issueCaller":                         confirmedProposal,
	"labelTrainingOutcome":                confirmedProposal,
	"promoteConfigGroupShadow":            confirmedProposal,
	"purgeExpiredContentCaptures":         typedProposal,
	"putConfigGroup":                      confirmedProposal,
	"putProject":                          confirmedProposal,
	"putProjectMembership":                confirmedProposal,
	"putProjectEnvironmentMembership":     confirmedProposal,
	"putRetentionPolicy":                  confirmedProposal,
	"removeConfigGroupTarget":             confirmedProposal,
	"replaceConfigGroupTargets":           confirmedProposal,
	"replacePolicyRoleMembership":         confirmedProposal,
	"replacePolicyRule":                   confirmedProposal,
	"replacePolicySet":                    confirmedProposal,
	"revokeAdminClientCredential":         typedProposal,
	"revokeCaller":                        typedProposal,
	"rollbackConfigGroup":                 typedProposal,
	"rollbackConfigSet":                   typedProposal,
	"rollbackPolicySet":                   typedProposal,
	"rotateCaller":                        typedProposal,
	"saveAdminSecurityPostureReport":      confirmedProposal,
	"simulatePolicySet":                   confirmedProposal,
	"startConfigGroupShadow":              confirmedProposal,
	"startControlPlaneBackup":             confirmedProposal,
	"stopConfigGroupShadow":               confirmedProposal,
	"updateAdminClient":                   confirmedProposal,
	"issuePreparedHoneytoken":             sensitiveData,
	"updateCaller":                        confirmedProposal,
	"updateCallerQuota":                   confirmedProposal,
	"validateConfigGroupTargets":          confirmedProposal,
	"validatePolicySet":                   confirmedProposal,
	"validateProvider":                    confirmedProposal,
	"diffPolicySet":                       scopedRead,
	"errorsFallbacks":                     scopedRead,
	"getAdminClient":                      scopedRead,
	"getAdminClientAccessReview":          scopedRead,
	"getAdminMetrics":                     scopedRead,
	"getAdminMigrationStatus":             scopedRead,
	"getAdminProviderCatalogStatus":       scopedRead,
	"getAdminQuotaStatus":                 scopedRead,
	"getAdminReportOverview":              scopedRead,
	"getAdminReportRequest":               scopedRead,
	"getAdminReportSavings":               scopedRead,
	"getAdminReportSummary":               scopedRead,
	"getAdminReportVersion":               scopedRead,
	"getAdminRetentionStatus":             scopedRead,
	"getAdminSecurityOverview":            scopedRead,
	"getAdminSecurityPostureReport":       scopedRead,
	"getCFOReport":                        scopedRead,
	"getCallerQuota":                      scopedRead,
	"getConfigGroup":                      scopedRead,
	"getConfigGroupShadow":                scopedRead,
	"getConfigStatus":                     scopedRead,
	"getPolicyRoleMembership":             scopedRead,
	"getPolicyRule":                       scopedRead,
	"getPolicySet":                        scopedRead,
	"getProject":                          scopedRead,
	"getProvider":                         scopedRead,
	"latencyThroughput":                   scopedRead,
	"listAdminClients":                    scopedRead,
	"listAdminReportRequests":             scopedRead,
	"listAdminSecurityEvents":             scopedRead,
	"listCallers":                         scopedRead,
	"listConfigGroupHistory":              scopedRead,
	"listConfigGroups":                    scopedRead,
	"listConfigSets":                      scopedRead,
	"listModelCatalog":                    scopedRead,
	"listPolicyRoleMemberships":           scopedRead,
	"listPolicyRules":                     scopedRead,
	"listPolicySets":                      scopedRead,
	"listProjectMemberships":              scopedRead,
	"listProjectEnvironmentMemberships":   scopedRead,
	"listProjects":                        scopedRead,
	"listProviders":                       scopedRead,
	"modelGroupsByUser":                   scopedRead,
	"providerModelMix":                    scopedRead,
	"requestedModels":                     scopedRead,
	"savingsByGroup":                      scopedRead,
	"savingsByKey":                        scopedRead,
	"savingsByProject":                    scopedRead,
	"savingsByProviderModel":              scopedRead,
	"savingsByUser":                       scopedRead,
	"usageByCaller":                       scopedRead,
	"usageByKey":                          scopedRead,
}

// assistantProposalMetadata resolves a proposal by operation ID. The confirmation
// handler can use the canonical method, path, authorization checks, preconditions,
// and sensitive-response flag without trusting model-supplied metadata.
func (registry *AdminV1Registry) assistantProposalMetadata(id string) (Operation, assistantOperationPolicy, bool) {
	policy, ok := assistantOperationPolicies[id]
	if !ok || policy.Class != assistantPropose {
		return Operation{}, assistantOperationPolicy{}, false
	}
	op, mounted := registry.Lookup(id)
	if !mounted {
		return Operation{}, assistantOperationPolicy{}, false
	}
	return op, policy, true
}
