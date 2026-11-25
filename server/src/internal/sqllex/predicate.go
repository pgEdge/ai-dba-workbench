/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package sqllex

import (
	"errors"
	"fmt"
)

// This file checks that a caller-supplied WHERE condition is a simple
// predicate over the one table a query names, so that a tool which
// interpolates it (count_rows in package tools) cannot be made to read
// another table, the catalogs, the server's files or its configuration.
// A condition that holds a subquery, a set operation or a clause that
// changes the shape of the query can return or test rows from any table
// the connection's role can read, and so can a call to a function that
// runs a query given as text, dumps a relation or reads the catalogs.
// The query_database tool, a separate privilege, is the place for those.
//
// Functions are checked against a list of those allowed, rather than of
// those refused, because PostgreSQL ships hundreds of functions that
// read beyond a table and adds more in every release.
//
// What this cannot see: a user-defined view, operator, cast or domain
// that reads another table internally, or a user-defined function that
// overload resolution picks in place of an allowed pg_catalog one. Only
// the database knows what those do.

// ErrPredicateUnreadable is returned when a condition cannot be read
// reliably enough to check it: a U&"..." identifier that cannot be
// decoded, a UESCAPE clause, or unbalanced parentheses.
var ErrPredicateUnreadable = errors.New("could not be read as a simple predicate")

// PredicateRelation names the one table a predicate filters, as the
// query names it: Schema and Table exactly as PostgreSQL stores them,
// since the query quotes both. A qualified column reference in the
// predicate must be qualified with this table, or this schema and table.
type PredicateRelation struct {
	Schema string
	Table  string
}

// predicateRejectedKeywords maps each unquoted keyword that a simple
// predicate never holds to the construct it starts, as the error names
// it. SELECT and TABLE start a subquery, including the (TABLE t) form,
// and EXISTS takes one; the others start a set operation or a clause
// that follows WHERE and changes what the query returns. All are
// reserved words in PostgreSQL except FETCH, which a column could be
// named; such a column has to be written quoted, as "fetch".
var predicateRejectedKeywords = map[string]string{
	"select":    "a subquery (SELECT)",
	"table":     "a subquery (TABLE)",
	"exists":    "a subquery (EXISTS)",
	"union":     "a set operation (UNION)",
	"intersect": "a set operation (INTERSECT)",
	"except":    "a set operation (EXCEPT)",
	"group":     "a GROUP BY clause",
	"having":    "a HAVING clause",
	"order":     "an ORDER BY clause",
	"limit":     "a LIMIT clause",
	"offset":    "an OFFSET clause",
	"fetch":     "a FETCH clause",
	"window":    "a WINDOW clause",
	"into":      "an INTO clause",
}

// predicateTopLevelKeywords are rejected only outside parentheses, where
// they start a clause of the query itself: FOR starts a locking clause
// there, whilst inside parentheses it is part of SUBSTRING(x FOR n) or
// OVERLAY(... FOR n). Every subquery is already rejected, so a locking
// clause can only ever appear at the top level.
var predicateTopLevelKeywords = map[string]string{
	"for": "a locking clause (FOR)",
}

// allowedFunctionKind says how a name on allowedPredicateFunctions may
// be written.
type allowedFunctionKind int

const (
	// catalogFunction is a function in pg_catalog, which may be called
	// unquoted, quoted or qualified with pg_catalog. A database test
	// checks every such name against pg_proc.
	catalogFunction allowedFunctionKind = iota + 1
	// grammarFunction is a keyword that PostgreSQL's grammar reads as a
	// call (CAST, COALESCE, CURRENT_TIMESTAMP(3) and so on), which only
	// the unquoted, unqualified spelling means: quoted, it names a
	// function of that name, which pg_catalog does not have.
	grammarFunction
)

// allowedPredicateFunctions holds every function a predicate may call,
// by its name in lower case: comparison and null handling, string,
// numeric, date and time, and array and JSON functions that compute a
// value from their arguments alone. None reads a table, the catalogs, a
// file or the server's configuration, runs a query, or waits. format is
// left out because its %I and %L conversions build SQL text, and
// width_bucket and jsonb_exists because a filter does not need them.
var allowedPredicateFunctions = map[string]allowedFunctionKind{
	// Comparison and null handling.
	"coalesce": grammarFunction, "nullif": grammarFunction,
	"greatest": grammarFunction, "least": grammarFunction,

	// String functions.
	"lower": catalogFunction, "upper": catalogFunction,
	"length": catalogFunction, "char_length": catalogFunction,
	"character_length": catalogFunction, "octet_length": catalogFunction,
	"bit_length": catalogFunction,
	"substr":     catalogFunction, "substring": catalogFunction,
	"position": catalogFunction, "strpos": catalogFunction,
	"trim":  grammarFunction,
	"btrim": catalogFunction, "ltrim": catalogFunction, "rtrim": catalogFunction,
	"left": catalogFunction, "right": catalogFunction,
	"replace": catalogFunction, "concat": catalogFunction,
	"concat_ws": catalogFunction, "starts_with": catalogFunction,
	"split_part": catalogFunction, "lpad": catalogFunction,
	"rpad": catalogFunction, "reverse": catalogFunction,
	"initcap": catalogFunction, "md5": catalogFunction,
	"regexp_like": catalogFunction, "regexp_match": catalogFunction,
	"regexp_replace": catalogFunction, "regexp_count": catalogFunction,
	"translate": catalogFunction, "overlay": catalogFunction,

	// Numeric functions.
	"abs": catalogFunction, "round": catalogFunction,
	"trunc": catalogFunction, "floor": catalogFunction,
	"ceil": catalogFunction, "ceiling": catalogFunction,
	"mod": catalogFunction, "sign": catalogFunction,
	"power": catalogFunction, "sqrt": catalogFunction,

	// Date and time functions.
	"now": catalogFunction, "date_trunc": catalogFunction,
	"date_part": catalogFunction, "extract": catalogFunction,
	"age": catalogFunction, "make_date": catalogFunction,
	"make_timestamp": catalogFunction, "make_interval": catalogFunction,
	"to_timestamp": catalogFunction, "to_date": catalogFunction,
	"to_char": catalogFunction, "to_number": catalogFunction,
	"justify_days": catalogFunction, "justify_hours": catalogFunction,
	"justify_interval": catalogFunction, "isfinite": catalogFunction,
	"clock_timestamp": catalogFunction, "statement_timestamp": catalogFunction,
	"transaction_timestamp": catalogFunction,
	"current_timestamp":     grammarFunction, "current_time": grammarFunction,
	"localtimestamp": grammarFunction, "localtime": grammarFunction,
	"overlaps": catalogFunction,

	// Array and JSON functions.
	"array_length": catalogFunction, "cardinality": catalogFunction,
	"array_position": catalogFunction, "array_to_string": catalogFunction,
	"jsonb_typeof": catalogFunction, "json_typeof": catalogFunction,
	"jsonb_array_length": catalogFunction, "json_array_length": catalogFunction,
	"jsonb_path_exists": catalogFunction, "jsonb_path_match": catalogFunction,
	"jsonb_extract_path_text": catalogFunction,
	"json_extract_path_text":  catalogFunction,

	// Type conversion and an interval with a precision, INTERVAL(p).
	"cast":     grammarFunction,
	"interval": catalogFunction,
}

// nonCallKeywords are the unquoted keywords that an opening parenthesis
// may follow without the two making a call: a parenthesised operand of
// AND, OR, NOT, IN, ANY, ALL, SOME, BETWEEN, IS DISTINCT FROM, CASE and
// the rest, and the ARRAY(...) and ROW(...) constructors. Every one is a
// reserved word or one that cannot name a function, so none of them can
// be a call written unquoted. Words such as LIKE and ESCAPE, which can
// name a function, are not here: their operands need no parentheses,
// and a call to a function of that name is refused.
var nonCallKeywords = map[string]bool{
	"and": true, "or": true, "not": true, "in": true,
	"any": true, "all": true, "some": true,
	"array": true, "row": true,
	"between": true, "symmetric": true, "asymmetric": true,
	"distinct": true, "from": true, "for": true, "to": true,
	"case": true, "when": true, "then": true, "else": true,
	"both": true, "leading": true, "trailing": true, "placing": true,
	"variadic": true,
}

// oidAliasTypes are the types whose input or output looks a name up in
// the catalogs: the OID alias types (regclass and the rest), which turn
// an OID into an object's name and back, and aclitem, whose input looks
// up role names. A cast to one, a literal of one or a column read as one
// would read the catalogs, so a predicate may not name any of them
// anywhere.
var oidAliasTypes = map[string]bool{
	"regclass": true, "regproc": true, "regprocedure": true,
	"regoper": true, "regoperator": true, "regtype": true,
	"regrole": true, "regnamespace": true, "regconfig": true,
	"regdictionary": true, "regcollation": true,
	"aclitem": true,
}

// CheckPredicateUnderAnyReading checks sql with CheckPredicate under
// both readings of a plain '...' literal (see StringReadings), for a
// caller that does not know the server's standard_conforming_strings
// setting, because a keyword that one reading hides inside a literal is
// code under the other.
func CheckPredicateUnderAnyReading(sql string, rel PredicateRelation) error {
	for _, reading := range StringReadings {
		if err := CheckPredicate(sql, reading, rel); err != nil {
			return err
		}
	}
	return nil
}

// CheckPredicate reports whether sql, read under the given reading of a
// plain '...' literal, is a simple predicate over rel, returning an
// error that names the first construct that is not, without quoting the
// caller's text:
//
//   - an unquoted keyword from predicateRejectedKeywords anywhere, or one
//     from predicateTopLevelKeywords outside parentheses;
//   - a call to any function not on allowedPredicateFunctions, or to one
//     qualified with a schema other than pg_catalog;
//   - a name from oidAliasTypes, anywhere;
//   - a qualified name that is not a column of rel (rel.Table.col or
//     rel.Schema.rel.Table.col), a type qualified with pg_catalog, or a
//     call qualified with pg_catalog, and any other dot, since
//     PostgreSQL reads arg.func, and (expr).func, as func(arg);
//   - a number with an identifier character, $ or quote glued to it.
//
// Text inside string literals, quoted identifiers, dollar quotes and
// comments is never read as a keyword or a name, so name = 'select' and
// "select" = 1 are predicates. A keyword written after a dot that
// follows a name is a column label (t.order), as PostgreSQL's grammar
// reads it, and is allowed.
//
// A name followed by an opening parenthesis is a call unless it is a
// keyword from nonCallKeywords or a type name that takes a modifier
// after :: or after AS inside CAST (numeric(10,2), character
// varying(20)). A function name is matched as PostgreSQL resolves it
// (see callToken.exact), so U&"\006Cower" is lower, whilst "LOWER" is a
// different function and is refused.
//
// It fails closed, returning ErrPredicateUnreadable, when it cannot
// tokenise sql (see tokenizeForCalls) or the parentheses do not balance.
func CheckPredicate(sql string, reading StringReading, rel PredicateRelation) error {
	tokens, ok := tokenizeForCalls(sql, reading)
	if !ok {
		return ErrPredicateUnreadable
	}
	for _, tok := range tokens {
		if tok.glued {
			return errors.New("contains a number with a letter, underscore, $ or quote " +
				"directly after it, which is not allowed; put a space after the number")
		}
	}
	inCast, ok := castParentheses(tokens)
	if !ok {
		return ErrPredicateUnreadable
	}

	p := predicateChecker{tokens: tokens, inCast: inCast, rel: rel,
		chainDot: make([]bool, len(tokens))}
	depth := 0
	for k, tok := range tokens {
		switch tok.kind {
		case openParenToken:
			depth++
		case closeParenToken:
			depth--
		case dotToken:
			if !p.chainDot[k] {
				return errors.New("contains a field selection (a dot after an expression), " +
					"which is not allowed")
			}
		case nameToken:
			if k > 0 && tokens[k-1].kind == dotToken {
				continue // checked with the name that starts its chain
			}
			if err := p.checkChain(k, depth); err != nil {
				return err
			}
		}
	}
	return nil
}

// castParentheses reports, for each token, whether the innermost
// parenthesis open around it is the argument list of CAST, and whether
// the parentheses balance.
func castParentheses(tokens []callToken) (inCast []bool, ok bool) {
	inCast = make([]bool, len(tokens))
	var stack []bool
	for k, tok := range tokens {
		switch tok.kind {
		case openParenToken:
			stack = append(stack, k > 0 && isExactKeyword(tokens[k-1], "cast"))
		case closeParenToken:
			if len(stack) == 0 {
				return nil, false
			}
			stack = stack[:len(stack)-1]
		}
		inCast[k] = len(stack) > 0 && stack[len(stack)-1]
	}
	return inCast, len(stack) == 0
}

// isExactKeyword reports whether tok is the unquoted word keyword,
// matched as PostgreSQL matches keywords, folding ASCII letters only. A
// check that allows something on a keyword uses it rather than
// callToken.isKeyword, whose wider folding suits a check that refuses.
func isExactKeyword(tok callToken, keyword string) bool {
	return tok.kind == nameToken && !tok.quoted && tok.exact == keyword
}

// predicateChecker holds what CheckPredicate's checks of each chain of
// dotted names share.
type predicateChecker struct {
	tokens []callToken
	inCast []bool
	rel    PredicateRelation
	// chainDot marks each dot that joins two names of a chain checked
	// so far; any other dot is a field selection.
	chainDot []bool
}

// checkChain checks the chain of dotted names that starts at the name
// tokens[start], at the given parenthesis depth: a, a.b or a.b.c.
func (p *predicateChecker) checkChain(start, depth int) error {
	tokens := p.tokens
	end := start
	for end+2 < len(tokens) && tokens[end+1].kind == dotToken &&
		tokens[end+2].kind == nameToken {
		p.chainDot[end+1] = true
		end += 2
	}
	var names []callToken
	for k := start; k <= end; k += 2 {
		names = append(names, tokens[k])
	}

	for i, tok := range names {
		if err := checkPredicateWord(tok, i > 0, depth); err != nil {
			return err
		}
	}

	if p.isTypeName(start, end) {
		if len(names) == 1 || (len(names) == 2 && names[0].exact == "pg_catalog") {
			return nil
		}
		return errors.New("names a type qualified with a schema other than pg_catalog, " +
			"which is not allowed")
	}

	called := end+1 < len(tokens) && tokens[end+1].kind == openParenToken
	switch {
	case called && len(names) == 1:
		return p.checkCall(end)
	case called:
		if len(names) == 2 && names[0].exact == "pg_catalog" {
			if allowedPredicateFunctions[names[1].exact] == catalogFunction {
				return nil
			}
			return errFunctionNotAllowed
		}
		return errors.New("calls a function qualified with a schema other than pg_catalog, " +
			"which is not allowed")
	case len(names) == 1:
		return nil
	case len(names) == 2 && names[0].exact == p.rel.Table,
		len(names) == 3 && names[0].exact == p.rel.Schema && names[1].exact == p.rel.Table:
		return nil
	default:
		return errors.New("qualifies a name with something other than the named table, " +
			"which is not allowed")
	}
}

// errFunctionNotAllowed is the error for a call to a function that is
// not on allowedPredicateFunctions. It does not name the function, so
// that the caller's text is never echoed.
var errFunctionNotAllowed = errors.New("calls a function that count_rows does not allow")

// checkPredicateWord checks one name of a chain for a rejected keyword
// or an OID alias type. label is set for a name after a dot, which the
// grammar reads as a column label even when it is spelled as a keyword.
func checkPredicateWord(tok callToken, label bool, depth int) error {
	if oidAliasTypes[tok.text] {
		return fmt.Errorf("names the %s type, which reads the catalogs", tok.text)
	}
	if tok.quoted || label {
		return nil
	}
	if what, ok := predicateRejectedKeywords[tok.text]; ok {
		return fmt.Errorf("contains %s, which is not allowed", what)
	}
	if what, ok := predicateTopLevelKeywords[tok.text]; ok && depth == 0 {
		return fmt.Errorf("contains %s, which is not allowed", what)
	}
	return nil
}

// checkCall checks the unqualified name at tokens[k], which an opening
// parenthesis follows.
func (p *predicateChecker) checkCall(k int) error {
	tok := p.tokens[k]
	if !tok.quoted && (nonCallKeywords[tok.exact] ||
		// AT TIME ZONE (expr): ZONE can name a function, TIME cannot.
		(tok.exact == "zone" && k > 0 && isExactKeyword(p.tokens[k-1], "time"))) {
		return nil
	}
	switch allowedPredicateFunctions[tok.exact] {
	case catalogFunction:
		return nil
	case grammarFunction:
		if !tok.quoted {
			return nil
		}
	}
	return errFunctionNotAllowed
}

// typeWordsBefore maps the last word of a type name of several words
// that takes a modifier to the words that may come before it, so that
// isTypeName can find the start of character varying(20) and its kin.
var typeWordsBefore = map[string]map[string]bool{
	"varying":   {"character": true, "char": true, "nchar": true, "bit": true},
	"character": {"national": true},
	"char":      {"national": true},
}

// isTypeName reports whether the chain of names tokens[start..end] is a
// type name: one written after :: or after AS inside CAST, including the
// words before it in a type of several words, such as character in
// ::character varying(20). An opening parenthesis after a type name
// starts its modifier, not a call.
func (p *predicateChecker) isTypeName(start, end int) bool {
	tokens := p.tokens
	first := start
	if start == end {
		for first > 0 && tokens[first-1].kind == nameToken && !tokens[first-1].quoted &&
			typeWordsBefore[tokens[first].exact][tokens[first-1].exact] {
			first--
		}
	}
	if first == 0 {
		return false
	}
	prev := tokens[first-1]
	return prev.kind == typeCastToken ||
		(isExactKeyword(prev, "as") && p.inCast[first-1])
}
