package mcp

type HealthServer struct {
	Name           string  `json:"name"`
	Source         string  `json:"source"`
	Scope          string  `json:"scope"`
	Admission      *string `json:"admission"`
	Required       bool    `json:"required"`
	Transport      string  `json:"transport"`
	Connection     string  `json:"connection"`
	Authentication string  `json:"authentication"`
}

type Health struct {
	ConnectionCheck string         `json:"connection_check"`
	Servers         []HealthServer `json:"servers"`
	Issues          []string       `json:"configuration_issues"`
	InspectionError *string        `json:"inspection_error"`
}

// LocalHealth reads the inventory without connecting to any configured server.
func LocalHealth(storage, cwd string) Health {
	h := Health{ConnectionCheck: "not_checked", Servers: []HealthServer{}, Issues: []string{}}
	servers, issues, err := Inventory(storage, cwd)
	if err != nil {
		message := err.Error()
		h.InspectionError = &message
		return h
	}
	h.Issues = append(h.Issues, issues...)
	for _, server := range servers {
		source := server.Source
		if source == "project" {
			source = "workspace"
		}
		h.Servers = append(h.Servers, HealthServer{Name: server.Name, Source: source, Scope: source, Admission: server.admission,
			Required: server.required, Transport: server.Transport, Connection: "not_checked", Authentication: "not_checked"})
	}
	return h
}
