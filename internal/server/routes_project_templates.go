package server

import "net/http"

// Projects saved as templates (ADR 0124).
var projectTemplateRoutes = []route{
	{Method: http.MethodGet, Path: "/projects/{projectID}/template", Access: accessAdmin,
		Description: "What a template saved from an environment would hold: its services, and each value to decide about. Values that are secret are named and not shown.",
		Request:     projectEnvParams{}, Response: templateDraft{}, Handler: (*Server).draftTemplate},
	{Method: http.MethodPost, Path: "/projects/{projectID}/template", Access: accessAdmin, NoAsk: onlyAdds,
		Description: "Saves an environment as a template of the project's workspace. Every value the draft lists needs a decision; a secret one cannot be kept.",
		Request:     saveTemplateRequest{}, Response: ProjectTemplate{}, Status: http.StatusCreated, Handler: (*Server).saveTemplate},
	{Method: http.MethodPost, Path: "/projects/{projectID}/templates/{templateID}", Access: accessMember, NoAsk: onlyAdds,
		Description: "Creates a saved template's services in every environment of the project and deploys them. What the template asks for must be answered.",
		Request:     useTemplateRequest{}, Response: []Service{}, Status: http.StatusCreated, Handler: (*Server).useTemplate},
	{Method: http.MethodGet, Path: "/workspaces/{workspaceID}/templates", Access: accessMember,
		Request: workspaceParams{}, Response: []ProjectTemplate{}, Handler: (*Server).listProjectTemplates},
	{Method: http.MethodDelete, Path: "/workspaces/{workspaceID}/templates/{templateID}", Access: accessAdmin, Ask: askDeleteTemplate,
		Description: "Projects made from it stay as they are.",
		Request:     projectTemplateParams{}, Status: http.StatusNoContent, Handler: (*Server).deleteProjectTemplate},
}
