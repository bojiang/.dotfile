package nltest

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strings"
)

// FormatReport writes report in one of: text, json, junit, github.
func FormatReport(w io.Writer, report Report, format string) error {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		return writeTextReport(w, report)
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	case "junit":
		return writeJUnitReport(w, report)
	case "github":
		if err := writeTextReport(w, report); err != nil {
			return err
		}
		return writeGitHubOutputs(w, report)
	default:
		return fmt.Errorf("unknown output format %q (expected text, json, junit, github)", format)
	}
}

func writeTextReport(w io.Writer, report Report) error {
	for _, res := range report.Results {
		detail := res.Summary
		if res.Status == StatusSkip {
			detail = res.SkipReason
		}
		if _, err := fmt.Fprintf(w, "[%-5s] %s (%dms) — %s\n",
			res.Status, res.RuleID, res.DurationMS, detail); err != nil {
			return err
		}
		if res.SelectionReason != "" {
			if _, err := fmt.Fprintf(w, "        included: %s\n", res.SelectionReason); err != nil {
				return err
			}
		}
		for _, ev := range res.Evidence {
			if _, err := fmt.Fprintf(w, "        evidence: %s\n", ev); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintf(w, "\nNL Test: %d total, %d passed, %d failed, %d skipped, %d errors (%dms)\n",
		report.Total, report.Passed, report.Failed, report.Skipped, report.Errors, report.DurationMS)
	return err
}

type junitTestSuites struct {
	XMLName xml.Name         `xml:"testsuites"`
	Suites  []junitTestSuite `xml:"testsuite"`
}

type junitTestSuite struct {
	Name      string          `xml:"name,attr"`
	Tests     int             `xml:"tests,attr"`
	Failures  int             `xml:"failures,attr"`
	Errors    int             `xml:"errors,attr"`
	Skipped   int             `xml:"skipped,attr"`
	Time      string          `xml:"time,attr"`
	TestCases []junitTestCase `xml:"testcase"`
}

type junitTestCase struct {
	Name      string        `xml:"name,attr"`
	ClassName string        `xml:"classname,attr"`
	Time      string        `xml:"time,attr"`
	Skipped   *junitSkipped `xml:"skipped,omitempty"`
	Failure   *junitFailure `xml:"failure,omitempty"`
	Error     *junitFailure `xml:"error,omitempty"`
}

type junitSkipped struct {
	Message string `xml:"message,attr,omitempty"`
}

type junitFailure struct {
	Message string `xml:"message,attr"`
	Body    string `xml:",chardata"`
}

func writeJUnitReport(w io.Writer, report Report) error {
	suite := junitTestSuite{
		Name:     "nl-test",
		Tests:    report.Total,
		Failures: report.Failed,
		Errors:   report.Errors,
		Skipped:  report.Skipped,
		Time:     fmt.Sprintf("%.3f", float64(report.DurationMS)/1000.0),
	}
	for _, res := range report.Results {
		tc := junitTestCase{
			Name:      res.RuleID,
			ClassName: "nl-test",
			Time:      fmt.Sprintf("%.3f", float64(res.DurationMS)/1000.0),
		}
		switch res.Status {
		case StatusSkip:
			tc.Skipped = &junitSkipped{Message: res.SkipReason}
		case StatusFail:
			tc.Failure = &junitFailure{
				Message: res.Summary,
				Body:    strings.Join(res.Evidence, "\n"),
			}
		case StatusError:
			tc.Error = &junitFailure{
				Message: res.Summary,
			}
		}
		suite.TestCases = append(suite.TestCases, tc)
	}
	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(junitTestSuites{Suites: []junitTestSuite{suite}}); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}

func writeGitHubOutputs(w io.Writer, report Report) error {
	for _, res := range report.Results {
		if res.Status == StatusFail || res.Status == StatusError {
			msg := strings.ReplaceAll(res.Summary, "\n", " ")
			if _, err := fmt.Fprintf(w, "::error file=%s,title=NL Test %s::%s\n", res.RulePath, res.RuleID, msg); err != nil {
				return err
			}
		}
	}
	summaryPath := os.Getenv("GITHUB_STEP_SUMMARY")
	if summaryPath == "" {
		return nil
	}
	var b strings.Builder
	b.WriteString("### NL Test Results\n\n")
	fmt.Fprintf(&b, "- Total: %d | Passed: %d | Failed: %d | Skipped: %d | Errors: %d\n\n",
		report.Total, report.Passed, report.Failed, report.Skipped, report.Errors)
	b.WriteString("| Test | Status | Duration | Summary |\n")
	b.WriteString("| --- | --- | ---: | --- |\n")
	for _, res := range report.Results {
		detail := res.Summary
		if res.Status == StatusSkip {
			detail = res.SkipReason
		}
		detail = strings.ReplaceAll(detail, "|", "\\|")
		detail = strings.ReplaceAll(detail, "\n", " ")
		fmt.Fprintf(&b, "| `%s` | %s | %dms | %s |\n",
			res.RuleID, res.Status, res.DurationMS, detail)
	}
	f, err := os.OpenFile(summaryPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.WriteString(f, b.String())
	return err
}
