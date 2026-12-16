package httpapi

// Text generators are assistants, so a custom role grades them under the
// assistants area. These rules join orbitRules at start.
func init() {
	for k, v := range map[string]rule{
		"GET /text-generators":                      byVerb(aAssistants).listing(aAssistants),
		"POST /text-generators":                     byVerb(aAssistants).creating(aAssistants),
		"POST /assistants/{assistantID}/completion": asView(aAssistants),
	} {
		orbitRules[k] = v
	}
}
