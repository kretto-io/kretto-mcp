package metrics

import "strings"

// routeTemplate maps a kretto API path to the route template of the specification, so the route
// label is a closed set of the API surface instead of raw paths with task ids
func routeTemplate(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 3 || parts[0] != "api" || parts[1] != "v1" {
		return "unmatched"
	}

	switch len(parts) {
	case 3:
		switch path {
		case "/api/v1/jobs", "/api/v1/cronjobs", "/api/v1/actions", "/api/v1/action-executions":
			return path
		}

	case 4:
		switch parts[2] {
		case "jobs":
			return "/api/v1/jobs/{id}"

		case "executions":
			return "/api/v1/executions/{id}"

		case "actions":
			return "/api/v1/actions/{name}"

		case "action-executions":
			return "/api/v1/action-executions/{id}"

		case "auth":
			if parts[3] == "login" || parts[3] == "logout" || parts[3] == "status" {
				return "/api/v1/auth/" + parts[3]
			}

		case "queue":
			if parts[3] == "length" {
				return "/api/v1/queue/length"
			}
		}

	case 5:
		switch parts[2] {
		case "jobs":
			if parts[4] == "suspend" || parts[4] == "resume" {
				return "/api/v1/jobs/{id}/" + parts[4]
			}

		case "cronjobs":
			if parts[4] == "run" {
				return "/api/v1/cronjobs/{name}/run"
			}

		case "queue":
			if parts[4] == "messages" || parts[4] == "requeue" {
				return "/api/v1/queue/{queueType}/" + parts[4]
			}
		}

	case 6:
		switch parts[2] {
		case "queue":
			if parts[4] == "messages" {
				return "/api/v1/queue/{queueType}/messages/{id}"
			}

		case "action-executions":
			if parts[4] == "delivery" && parts[5] == "replay" {
				return "/api/v1/action-executions/{id}/delivery/replay"
			}
		}
	}

	return "unmatched"
}
