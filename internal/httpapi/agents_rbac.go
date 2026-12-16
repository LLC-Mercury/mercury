package httpapi

// Agents are assistants, so a custom role grades them under the assistants
// area. Skills belong to the same area. These rules join orbitRules at start.
func init() {
	for k, v := range map[string]rule{
		"GET /agents":                                     byVerb(aAssistants).listing(aAssistants),
		"POST /agents":                                    byVerb(aAssistants).creating(aAssistants),
		"GET /skills":                                     byVerb(aAssistants),
		"POST /skills":                                    byVerb(aAssistants),
		"POST /skills/upload":                             byVerb(aAssistants),
		"GET /skills/{skillID}":                           byVerb(aAssistants),
		"PUT /skills/{skillID}":                           byVerb(aAssistants),
		"DELETE /skills/{skillID}":                        byVerb(aAssistants),
		"GET /skills/{skillID}/export":                    byVerb(aAssistants),
		"GET /assistants/{assistantID}/files":             byVerb(aAssistants),
		"POST /assistants/{assistantID}/files":            byVerb(aAssistants),
		"DELETE /assistants/{assistantID}/files/{fileID}": byVerb(aAssistants),
		"POST /assistants/{assistantID}/build":            asEdit(aAssistants),
	} {
		orbitRules[k] = v
	}
}
