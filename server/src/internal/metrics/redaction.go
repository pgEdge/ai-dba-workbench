/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package metrics

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pgedge/ai-workbench/pkg/pgsettings"
	"github.com/pgedge/ai-workbench/pkg/redact"
)

// This file holds the rules that keep credentials out of collected
// metrics on every route that returns them: query_datastore,
// GET /api/v1/metrics/latest, the latest-rows mode of
// GET /api/v1/metrics/query, the statement text of
// GET /api/v1/metrics/top-queries, and the setting values of
// configuration-change events on GET /api/v1/timeline/events (the
// get_timeline_events tool lists no event details). A column whose name
// marks it as a secret is never returned, and the values in
// ProbeRedactions are masked in the SQL that reads them, so a filter or
// sort sees only the masked value. TestCredentialTableReadersAreReviewed
// fails when other server code reads a table that can hold a
// credential without these helpers or a review.

// secretColumnFragments are name fragments that mark a column as
// holding a credential (redact.SecretColumnFragments). A metric
// column whose name contains one is never offered, so a future probe
// cannot expose a secret by accident.
var secretColumnFragments = redact.SecretColumnFragments()

// secretNamePatterns are the regular expressions, matched against a
// lower-cased setting or option name, that mark its value as possibly
// holding a credential: every secretColumnFragments entry, plus
// patterns too broad for column names. Masking a harmless value is
// acceptable; exposing a credential is not.
var secretNamePatterns = append(slices.Clone(secretColumnFragments),
	"pass$", "key$", "api_?key", "access_key", "salt")

// textSecretNamePatterns are the names whose value is masked in free
// text (redact.TextSecretNamePatterns).
var textSecretNamePatterns = redact.TextSecretNamePatterns()

// nonCredentialSettings match secretNamePatterns but hold no secret, so
// pg_settings shows their values. The list is pkg/pgsettings', which the
// collector also uses.
var nonCredentialSettings = pgsettings.NonCredentialSettings()

// IsSecretColumnName reports whether a column name looks like it holds
// a credential or other secret.
func IsSecretColumnName(name string) bool {
	lower := strings.ToLower(name)
	for _, fragment := range secretColumnFragments {
		if strings.Contains(lower, fragment) {
			return true
		}
	}
	return false
}

// ProbeRedaction says which columns of a probe are masked, as described
// at ProbeRedactions.
type ProbeRedaction struct {
	KeyColumn     string
	Columns       []string
	OptionColumns []string
	TextColumns   []string
	WholeColumns  []string
	Note          string
}

// ProbeRedactions lists, per probe, the values that can carry a
// credential no column-name check can catch, so they are masked:
// Columns hold a setting's value and KeyColumn names the setting (a
// credential-bearing setting such as primary_conninfo can hold a
// password), OptionColumns are text[] columns of name=value options
// (pg_hba.conf's ldapbindpasswd and radiussecrets hold one in clear
// text), and TextColumns hold free text, such as SQL statements and
// replicated row images, that can quote a password. WholeColumns can
// quote a credential in a form no pattern catches, as
// pg_hba_file_rules.error quotes an option it cannot parse, so a
// non-empty value is masked entirely. Note is added to the probe's
// description.
var ProbeRedactions = map[string]ProbeRedaction{
	"pg_settings": {
		KeyColumn: "name", Columns: []string{"setting", "reset_val", "boot_val"},
		Note: SettingRedactionNote,
	},
	"pg_hba_file_rules": {
		OptionColumns: []string{"options"}, WholeColumns: []string{"error"},
		Note: OptionsRedactionNote,
	},
	"pg_stat_activity":   {TextColumns: []string{"query"}, Note: TextRedactionNote},
	"pg_stat_statements": {TextColumns: []string{"query"}, Note: TextRedactionNote},
	"spock_exception_log": {
		TextColumns: []string{"ddl_statement", "error_message", "local_tup", "remote_old_tup", "remote_new_tup"},
		Note:        TextRedactionNote + " Row images are returned as text.",
	},
	"spock_resolutions": {TextColumns: []string{"local_tuple", "remote_tuple"}, Note: TextRedactionNote},
}

// credentialSettings are setting names whose value can carry a
// credential. Any setting whose name contains a secretNamePatterns entry
// is masked as well, which covers an extension setting such as
// myext.password. The list is pkg/pgsettings', from which the collector
// redacts the same settings before storing them.
var credentialSettings = pgsettings.CredentialSettings()

// RedactedValue replaces a masked value, as PostgreSQL masks a password
// in pg_stat_wal_receiver.conninfo.
const RedactedValue = redact.RedactedValue

// SettingRedactionNote, OptionsRedactionNote and TextRedactionNote are
// appended to the description of a probe in ProbeRedactions, so
// describe_datastore says which values are masked.
const (
	SettingRedactionNote = "Values of settings that can hold a credential, such as primary_conninfo, are shown as " +
		RedactedValue + "."
	OptionsRedactionNote = "Values of options that can hold a credential, such as ldapbindpasswd and " +
		"radiussecrets, are shown as " + RedactedValue + ", and so is a non-empty error, which can quote an " +
		"option."
	TextRedactionNote = "Passwords in known forms in SQL text and row data, such as PASSWORD '...', " +
		"password=... in a connection string and the value of a JSON key naming a password or secret, " +
		"are shown as " + RedactedValue + "; other sensitive text, including passwords in other forms, " +
		"is returned as stored."
)

// textRedactions are the password forms RedactedText masks in SQL,
// defined in pkg/redact, which the alerter applies in Go with redact.Text.
var textRedactions = redact.TextRedactions()

// sqlStringLiteral quotes a constant as an escape string literal,
// doubling quotes and backslashes, so it means the same whatever
// standard_conforming_strings is set to. It is used only for the
// constants in textRedactions, never caller input.
func sqlStringLiteral(v string) string {
	return "E'" + strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), "'", "''") + "'"
}

// RedactedText returns value, cast to text and cut to
// redact.MaxTextLength characters, as redact.Text cuts it, with every
// textRedactions pattern masked. A NULL value stays NULL.
func RedactedText(value string) string {
	out := "left(" + value + "::text, " + strconv.Itoa(redact.MaxTextLength) + ")"
	for _, r := range textRedactions {
		out = "regexp_replace(" + out + ", " + sqlStringLiteral(r.Pattern) + ", " +
			sqlStringLiteral(r.Replacement) + ", 'gi')"
	}
	return out
}

// credentialSettingCondition is true for a row whose setting name, the
// column reference name, is a credentialSettings entry or contains a
// secretNamePatterns entry. Every literal is a constant above, checked
// by TestCredentialSettingLiteralsAreSafe, so nothing from the caller
// reaches it.
func credentialSettingCondition(name string) string {
	lhs := "lower(" + name + ")"
	return "(" + lhs + " IN (" + sqlNameList(credentialSettings) + ") OR (" +
		secretNameMatch(lhs) + " AND " + lhs + " NOT IN (" + sqlNameList(nonCredentialSettings) + ")))"
}

// secretNameMatch is true when the lower-cased name lhs matches a
// secretNamePatterns entry.
func secretNameMatch(lhs string) string {
	return lhs + " ~ '(" + strings.Join(secretNamePatterns, "|") + ")'"
}

// MaskedOptions returns value, a text[] of name=value options, with the
// value of every option whose name matches secretNamePatterns replaced
// by RedactedValue, keeping the options' order. A NULL array stays NULL.
func MaskedOptions(value string) string {
	const opt = "o.opt"
	name := "split_part(" + opt + ", '=', 1)"
	return "CASE WHEN " + value + " IS NULL THEN NULL ELSE ARRAY(SELECT CASE WHEN strpos(" + opt +
		", '=') > 0 AND " + secretNameMatch("lower("+name+")") + " THEN " + name + " || '=" +
		RedactedValue + "' ELSE " + opt + " END FROM unnest(" + value +
		") WITH ORDINALITY AS o(opt, n) ORDER BY o.n) END"
}

// MaskedSetting returns value with RedactedValue in place of a non-empty
// value on a row whose setting name, the column reference name, can
// carry a credential. An empty or NULL value is kept, since it shows
// only that the setting is unset.
func MaskedSetting(value, name string) string {
	return "CASE WHEN " + credentialSettingCondition(name) + " AND " + value + " <> '' THEN '" +
		RedactedValue + "' ELSE " + value + " END"
}

// conninfoSettings are the credentialSettings whose value is a libpq
// connection string, such as primary_conninfo, rather than a shell
// command or an opaque secret.
var conninfoSettings = settingsWhere(pgsettings.IsConnectionStringSetting)

// shellCommandSettings are the credentialSettings whose value is a shell
// command, such as archive_command, from which pgsettings.RedactValue
// keeps the program name.
var shellCommandSettings = settingsWhere(pgsettings.IsShellCommandSetting)

// settingsWhere returns the credentialSettings for which match is true.
func settingsWhere(match func(string) bool) []string {
	var out []string
	for _, name := range credentialSettings {
		if match(name) {
			out = append(out, name)
		}
	}
	return out
}

// redactedShellCommandPattern matches exactly the values
// pgsettings.RedactShellCommand returns other than RedactedValue and a
// command of blanks alone: leading NAME=RedactedValue assignments,
// then, unless the command was assignments alone, a plain program name
// followed by RedactedValue if it had arguments. Such a value is its
// own redaction, so it holds nothing pgsettings.RedactValue would hide.
var redactedShellCommandPattern = func() string {
	masked := regexp.QuoteMeta(RedactedValue)
	assignment := "[A-Za-z_][A-Za-z0-9_]*=" + masked
	return "^(" + assignment + " )*(" + assignment + "|[A-Za-z0-9_./+~-]+( " + masked + ")?)$"
}()

// sqlNameList returns names as a comma-separated list of SQL literals.
// Every name is a constant from pkg/pgsettings, checked by
// TestCredentialSettingLiteralsAreSafe, so nothing from the caller
// reaches it.
func sqlNameList(names []string) string {
	quoted := make([]string, len(names))
	for i, v := range names {
		quoted[i] = "'" + v + "'"
	}
	return strings.Join(quoted, ", ")
}

// RedactedSetting returns SQL that masks a pg_settings value. On a row
// whose setting name, the column reference name, is a connection string
// setting, the value is kept as stored when the credential patterns
// (RedactedText) leave it unchanged, as they leave a value the collector
// already redacted with pgsettings.RedactValue, and is otherwise
// replaced whole by RedactedValue. On a row naming a shell command
// setting, such as archive_command, the value is kept as stored when it
// is already in the form pgsettings.RedactShellCommand returns, as the
// collector stores it (PGPASSWORD=******** pgbackrest ********), and is
// otherwise replaced whole. On a row naming any other setting that can
// carry a credential, a non-empty value is replaced by RedactedValue,
// as MaskedSetting replaces it. An empty or NULL value is kept. A value
// is never returned partly rewritten, because a pattern that takes a
// quote with the text it masks moves libpq's quote boundaries, so the
// pgsettings.RedactValue pass the server runs on the result could then
// read a password as part of another option's quoted value and miss it.
// GET /api/v1/metrics/latest, the latest-rows mode of
// GET /api/v1/metrics/query and the timeline's configuration changes
// use it, and query_datastore, which returns rows with no further
// redaction, keeps MaskedSetting.
func RedactedSetting(value, name string) string {
	return "CASE WHEN lower(" + name + ") IN (" + sqlNameList(conninfoSettings) + ") AND " + value +
		" <> '' THEN CASE WHEN " + RedactedText(value) + " = " + value + "::text THEN " + value +
		" ELSE '" + RedactedValue + "' END WHEN lower(" + name + ") IN (" + sqlNameList(shellCommandSettings) +
		") AND " + value + " <> '' THEN CASE WHEN " + value + "::text ~ " +
		sqlStringLiteral(redactedShellCommandPattern) + " THEN " + value + " ELSE '" + RedactedValue +
		"' END ELSE " + MaskedSetting(value, name) + " END"
}

// ColumnMask is how a probe column is masked before it is returned.
type ColumnMask int

const (
	// MaskNone returns the column as stored.
	MaskNone ColumnMask = iota
	// MaskOmit never returns the column.
	MaskOmit
	// MaskSetting masks a setting's value (MaskedSetting).
	MaskSetting
	// MaskOptions masks the secret options in a name=value array
	// (MaskedOptions).
	MaskOptions
	// MaskText masks known password forms in free text, returned as
	// text (RedactedText).
	MaskText
	// MaskWhole masks a non-empty value entirely (MaskedWhole).
	MaskWhole
)

// MaskedWhole returns value with RedactedValue in place of a non-empty
// value. An empty or NULL value is kept.
func MaskedWhole(value string) string {
	return "CASE WHEN " + value + " <> '' THEN '" + RedactedValue + "' ELSE " + value + " END"
}

// ProbeColumnMask returns how column of probe is masked, given all the
// probe's columns. A column whose name marks it as a secret is omitted,
// and so is a setting's value when the probe has no column naming the
// setting, since it cannot then be masked row by row.
func ProbeColumnMask(probe, column string, columns []string) ColumnMask {
	if IsSecretColumnName(column) {
		return MaskOmit
	}
	rule, ok := ProbeRedactions[probe]
	switch {
	case !ok:
		return MaskNone
	case slices.Contains(rule.OptionColumns, column):
		return MaskOptions
	case slices.Contains(rule.TextColumns, column):
		return MaskText
	case slices.Contains(rule.WholeColumns, column):
		return MaskWhole
	case slices.Contains(rule.Columns, column):
		if !slices.Contains(columns, rule.KeyColumn) {
			return MaskOmit
		}
		return MaskSetting
	}
	return MaskNone
}

// ReturnableColumns returns the columns of probe that may be returned,
// leaving out those ProbeColumnMask omits. It does not change columns,
// which may be a cached slice.
func ReturnableColumns(probe string, columns []string) []string {
	out := make([]string, 0, len(columns))
	for _, col := range columns {
		if ProbeColumnMask(probe, col, columns) != MaskOmit {
			out = append(out, col)
		}
	}
	return out
}

// SortableColumn reports whether column of probe may be an order_by
// column on the latest routes. A setting's value column (a
// ProbeRedactions Columns entry, such as pg_settings.setting) may not:
// the rows are sorted on the value as SQL masked it, before the
// pgsettings.RedactValue pass the server runs on the result, so sorting
// on it could tell a caller the order of a password that pass masks.
func SortableColumn(probe, column string) bool {
	return !slices.Contains(ProbeRedactions[probe].Columns, column)
}

// UnsortableColumnError is the message a latest route returns for an
// order_by column SortableColumn refuses.
func UnsortableColumnError(probe, column string) string {
	return fmt.Sprintf("Invalid order_by: column %q of probe %q holds a masked setting value and cannot be sorted on",
		column, probe)
}

// MaskedProbeColumn returns the expression that selects column of probe
// with any credential masked, given all the probe's columns and ref,
// which returns the SQL reference to a column. It returns false when
// the column must not be returned at all. A setting's value is masked
// with RedactedSetting, so a connection string keeps all but its
// passwords.
func MaskedProbeColumn(probe, column string, columns []string, ref func(string) string) (string, bool) {
	value := ref(column)
	switch ProbeColumnMask(probe, column, columns) {
	case MaskOmit:
		return "", false
	case MaskSetting:
		return RedactedSetting(value, ref(ProbeRedactions[probe].KeyColumn)), true
	case MaskOptions:
		return MaskedOptions(value), true
	case MaskText:
		return RedactedText(value), true
	case MaskWhole:
		return MaskedWhole(value), true
	}
	return value, true
}
