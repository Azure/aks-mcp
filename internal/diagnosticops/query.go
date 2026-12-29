package diagnosticops

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/Azure/aks-mcp/internal/core"
)

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// KQLLiteral quotes a value for insertion into one of the fixed templates.
// It is intentionally not exported as a general query builder.
func KQLLiteral(value string) (string, error) {
	if len(value) > 4096 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("invalid query value")
	}
	// Kusto string literals use backslash escaping. Double quotes avoid the
	// SQL-style quoting ambiguity and keep the generated query unambiguous.
	return `"` + strings.ReplaceAll(strings.ReplaceAll(value, `\`, `\\`), `"`, `\"`) + `"`, nil
}

func fixedTelemetryQuery(template TelemetryTemplate, resourceID string, start, end string, roles []string, role, operation string, success *bool, severity *int) (string, error) {
	_ = resourceID // The App Insights appId endpoint provides resource scope.
	base := map[TelemetryTemplate]string{
		TelemetryRequests:     "requests",
		TelemetryDependencies: "dependencies",
		TelemetryExceptions:   "exceptions",
		TelemetryTraces:       "traces",
	}[template]
	if base == "" {
		return "", fmt.Errorf("unsupported telemetry template")
	}
	q := base + " | where timestamp between (datetime(" + start + ") .. datetime(" + end + "))"
	if len(roles) == 0 {
		return "", fmt.Errorf("application has no configured roles")
	}
	roleLiterals := make([]string, 0, len(roles))
	for _, allowedRole := range roles {
		v, e := KQLLiteral(allowedRole)
		if e != nil {
			return "", e
		}
		roleLiterals = append(roleLiterals, v)
	}
	q += " | where cloud_RoleName in (" + strings.Join(roleLiterals, ",") + ")"
	if role != "" {
		v, e := KQLLiteral(role)
		if e != nil {
			return "", e
		}
		q += " | where cloud_RoleName == " + v
	}
	if operation != "" {
		v, e := KQLLiteral(operation)
		if e != nil {
			return "", e
		}
		q += " | where operation_Id == " + v
	}
	if success != nil && (template == TelemetryRequests || template == TelemetryDependencies) {
		q += fmt.Sprintf(" | where success == %t", *success)
	}
	if template == TelemetryTraces && severity != nil {
		q += fmt.Sprintf(" | where severityLevel >= %d", *severity)
	}
	projection := map[TelemetryTemplate]string{TelemetryRequests: "timestamp,name,resultCode,duration,success,cloud_RoleName,operation_Id", TelemetryDependencies: "timestamp,name,type,resultCode,duration,success,cloud_RoleName,operation_Id", TelemetryExceptions: "timestamp,type,outerMessage,cloud_RoleName,operation_Id", TelemetryTraces: "timestamp,severityLevel,message,cloud_RoleName,operation_Id"}[template]
	return q + " | order by timestamp desc | project " + projection, nil
}

func controlPlaneQuery(category ControlPlaneCategory, resourceID string, start, end time.Time, level string, dedicated bool) (string, error) {
	if !controlPlaneCategories[category] {
		return "", core.Invalid("unsupported control-plane category")
	}
	audit := category == "kube-audit" || category == "kube-audit-admin"
	if audit && level != "" {
		return "", core.Invalid("audit categories do not support level")
	}
	cat, e := KQLLiteral(string(category))
	if e != nil {
		return "", e
	}
	rid, e := KQLLiteral(resourceID)
	if e != nil {
		return "", e
	}
	table := "AzureDiagnostics"
	if dedicated {
		table = "AKSControlPlane"
		if category == "kube-audit" {
			table = "AKSAudit"
		}
		if category == "kube-audit-admin" {
			table = "AKSAuditAdmin"
		}
	}
	q := table + " | where _ResourceId =~ " + rid + " | where TimeGenerated between (datetime(" + start.Format(time.RFC3339Nano) + ") .. datetime(" + end.Format(time.RFC3339Nano) + "))"
	if !dedicated || !audit {
		q += " | where Category == " + cat
	}
	if audit {
		if dedicated {
			q += ` | project TimeGenerated, Level="", Message=strcat(tostring(Verb), " ", tostring(ObjectRef.resource), "/", tostring(ObjectRef.name), " status=", tostring(ResponseStatus.code))`
		} else {
			q += ` | extend audit=parse_json(log_s) | project TimeGenerated, Level="", Message=strcat(tostring(audit.verb), " ", tostring(audit.objectRef.resource), "/", tostring(audit.objectRef.name), " status=", tostring(audit.responseStatus.code))`
		}
	} else {
		if dedicated {
			q += ` | project TimeGenerated, Level=tostring(Level), Message=tostring(Message)`
		} else {
			q += ` | project TimeGenerated, Level=tostring(column_ifexists("level_s", "")), Message=tostring(log_s)`
		}
		q += ` | extend Level=tolower(Level) | extend Level=case(Level in ("i", "info", "information"), "info", Level in ("w", "warn", "warning"), "warning", Level in ("e", "f", "error", "fatal"), "error", Message matches regex @"^I\d{4}", "info", Message matches regex @"^W\d{4}", "warning", Message matches regex @"^[EF]\d{4}", "error", Level)`
		if level != "" {
			v, e := KQLLiteral(level)
			if e != nil {
				return "", e
			}
			q += " | where Level == " + v
		}
	}
	return q + " | order by TimeGenerated desc", nil
}

func fixedResourceURL(resourceID, child string) (string, error) {
	if !strings.HasPrefix(resourceID, "/subscriptions/") || strings.ContainsAny(resourceID, "?#%\\\r\n") {
		return "", fmt.Errorf("invalid resource id")
	}
	if child != "" && !safeName.MatchString(child) {
		return "", fmt.Errorf("invalid resource name")
	}
	return "https://management.azure.com" + strings.TrimSuffix(resourceID, "/") + func() string {
		if child == "" {
			return ""
		}
		return "/" + url.PathEscape(child)
	}() + "?api-version=2025-03-01", nil
}
