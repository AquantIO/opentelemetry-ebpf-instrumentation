// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package harvest // import "go.opentelemetry.io/obi/pkg/internal/transform/route/harvest"

import (
	"regexp"
	"strings"
)

var fastAPIPatterns = fastAPIArgPatterns(pyLit)

// fastAPIConstantPatterns match a path or prefix given as a name, which
// scanFastAPI resolves through the module's string constants.
var fastAPIConstantPatterns = fastAPIArgPatterns(pyName + `\s*[,)]`)

func fastAPIArgPatterns(arg string) []*regexp.Regexp {
	return []*regexp.Regexp{
		regexp.MustCompile(`^@` + pyObj + `(?:get|post|put|patch|delete|head|options|trace|api_route)\s*\(\s*` + arg),
		regexp.MustCompile(`^@` + pyObj + `(?:get|post|put|patch|delete|head|options|trace|api_route)\s*\([^)]*\bpath\s*=\s*` + arg),
		regexp.MustCompile(`\b` + pyObj + `add_api_route\s*\(\s*` + arg),
		regexp.MustCompile(`\b` + pyObj + `add_api_route\s*\([^)]*\bpath\s*=\s*` + arg),
		regexp.MustCompile(`\b(?:` + pyObj + `)?APIRouter\s*\([^)]*\bprefix\s*=\s*` + arg),
		regexp.MustCompile(`\b` + pyObj + `include_router\s*\([^)]*\bprefix\s*=\s*` + arg),
	}
}

var fastAPIStart = regexp.MustCompile(
	`(?:^@` + pyObj + `(?:get|post|put|patch|delete|head|options|trace|api_route)|\b` +
		pyObj + `(?:add_api_route|include_router)|\b(?:` + pyObj + `)?APIRouter)\s*\(`,
)

func scanFastAPI(line string, routes map[string]struct{}, constants map[string]string) {
	for _, re := range fastAPIPatterns {
		addPyMatch(routes, re, line)
	}

	for _, re := range fastAPIConstantPatterns {
		match := re.FindStringSubmatch(line)
		if match == nil {
			continue
		}

		if route, ok := constants[match[1]]; ok && strings.HasPrefix(route, "/") {
			routes[route] = struct{}{}
		}
	}
}

func startsFastAPI(line string) bool {
	return fastAPIStart.MatchString(line)
}
