package server

// Agent presets (assumption A7, audit CUX-03, CPR-05, CBE-05). A preset is a
// named set of grants, so a new agent is usable the moment it is created
// instead of after a trip to the Grants page. They are defined here, in code,
// so every workspace sees the same list and a preset can't name a tool the
// gateway doesn't have without a test noticing (TestPresetsNameRealTools).

// Preset is one starting point for a new agent.
type Preset struct {
	Slug        string   `json:"slug"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Tools       []string `json:"tools"`
	// SamplePeople offers to add the sample company's people and accounts,
	// which lookup_user and reset_password read.
	SamplePeople bool `json:"sample_people"`
	// Tracebase marks the preset whose connect step is a Tracebase
	// connection string rather than an MCP client.
	Tracebase bool `json:"tracebase,omitempty"`
}

// PresetCustom has no tools of its own: the request's grants are the list.
const PresetCustom = "custom"

// Presets in the order the web shows them.
var Presets = []Preset{
	{
		Slug:        "knowledge-reader",
		Title:       "Read-only knowledge agent",
		Description: "Searches this workspace's documents and quotes passages with citations. It can't change anything.",
		Tools:       []string{"search_documents", "get_passage"},
	},
	{
		Slug:         "support-triage",
		Title:        "Support triage",
		Description:  "Reads documents and looks people up in the directory to route a ticket.",
		Tools:        []string{"search_documents", "get_passage", "lookup_user"},
		SamplePeople: true,
	},
	{
		Slug:         "helpdesk-with-approval",
		Title:        "Helpdesk with approval",
		Description:  "Everything support triage does, plus password resets. Each reset waits in Approvals until a person approves it.",
		Tools:        []string{"search_documents", "get_passage", "lookup_user", "reset_password"},
		SamplePeople: true,
	},
	{
		Slug:         "tracebase",
		Title:        "Tracebase",
		Description:  "What Tracebase's Conduit sample needs: search, passages and approval-held password resets. Connect it to Tracebase with one paste.",
		Tools:        []string{"search_documents", "get_passage", "reset_password"},
		SamplePeople: true,
		Tracebase:    true,
	},
	{
		Slug:        PresetCustom,
		Title:       "Custom",
		Description: "Pick the tools yourself.",
		Tools:       []string{},
	},
}

func presetBySlug(slug string) (Preset, bool) {
	for _, p := range Presets {
		if p.Slug == slug {
			return p, true
		}
	}
	return Preset{}, false
}
