package httpapi

// Text generators are assistants, so a custom role grades them under the
// assistants area. These rules join orbitRules at start.
func init() {
	for k, v := range map[string]rule{
		"GET /text-generators":                      byVerb(aAssistants).listing(aAssistants),
		"POST /text-generators":                     byVerb(aAssistants).creating(aAssistants),
		"POST /assistants/{assistantID}/completion": asView(aAssistants),
		// Batches run the draft and spend the orbit's model budget: editing
		// level in the area, and editors and above in the service.
		"GET /assistants/{assistantID}/completion/template.csv":                  asEdit(aAssistants),
		"GET /assistants/{assistantID}/completion/batches":                       asEdit(aAssistants),
		"POST /assistants/{assistantID}/completion/batches":                      asEdit(aAssistants),
		"GET /assistants/{assistantID}/completion/batches/{batchID}":             asEdit(aAssistants),
		"GET /assistants/{assistantID}/completion/batches/{batchID}/results.csv": asEdit(aAssistants),
		"POST /assistants/{assistantID}/completion/batches/{batchID}/stop":       asEdit(aAssistants),
		"POST /assistants/{assistantID}/completion/batches/{batchID}/resume":     asEdit(aAssistants),
		"POST /assistants/{assistantID}/duplicate":                               asEdit(aAssistants).creating(aAssistants),
	} {
		orbitRules[k] = v
	}
}
