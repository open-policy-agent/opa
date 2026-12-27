# METADATA
# description: |
#   Expects policy input as provided by build/gen-checks-input.sh. The "pr" key
#   has the response of:
#   https://api.github.com/repos/open-policy-agent/opa/pulls/${PR_ID}
#
#   Runs without a "pr" key, like on a push to main, do nothing.
package pr

max_description_length := 1000

# Maintainers can write what they need. These authors are new to the project.
non_maintainer_associations := {"FIRST_TIMER", "FIRST_TIME_CONTRIBUTOR", "CONTRIBUTOR", "NONE"}

# METADATA
# entrypoint: true
deny contains $"PR description has {length} characters. Please shorten it to {max_description_length} or fewer." if {
	input.pr.author_association in non_maintainer_associations
	not _is_dependabot

	length := count(_written_description)
	length > max_description_length
}

deny contains "Please explain why this change is needed in the PR description." if {
	input.pr.author_association in non_maintainer_associations
	not _is_dependabot

	some section in regex.find_all_string_submatch_n(_why_section_pattern, _written_description, 1)
	trim_space(section[1]) == ""
}

deny contains "PR titles start with pkg/area/topic, (e.g. ast: Fix a bug)" if {
	not regex.match(`^[^:\s,]+(, [^:\s,]+)*: `, input.pr.title)
	not _is_release
}

_is_release if regex.match(`^(Release|Prepare|Integrate) `, input.pr.title)

_is_dependabot if input.pr.user.login == "dependabot[bot]"

# The template's guidance comments don't count as written by the author.
_written_description := regex.replace(input.pr.body, `(?s)<!--.*?-->`, "")

_why_section_pattern := `(?s)#+ *Why the changes in this PR are needed\?(.*?)(?:\n#+ |$)`
