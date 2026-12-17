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
	"strings"
)

// This file checks that a caller-supplied WHERE condition is a simple
// predicate over the one table a query names, so that a tool which
// interpolates it (count_rows in package tools) cannot be made to read
// another table, the catalogs, the server's files or its configuration.
// A condition that holds a subquery, a set operation or a clause that
// changes the shape of the query can return or test rows from any table
// the connection's role can read, and so can a call to a function that
// runs a query given as text, dumps a relation or reads the catalogs,
// and a cast to a type whose input or output reads them. The
// query_database tool, a separate privilege, is the place for those.
//
// Functions and types are checked against lists of those allowed, rather
// than of those refused, because PostgreSQL ships hundreds of functions
// that read beyond a table and adds more in every release, and because a
// type can be an array of one that reads the catalogs (_regclass), a
// table's row type (pg_authid) or a domain whose check calls anything.
//
// What this cannot see: a user-defined view, operator or cast that reads
// another table internally, or a user-defined function or type that
// overload resolution or the search path picks in place of an allowed
// pg_catalog one. Only the database knows what those do.

// ErrPredicateUnreadable is returned when a condition cannot be read
// reliably enough to check it: a U&"..." identifier that cannot be
// decoded, a UESCAPE clause, or unbalanced parentheses.
var ErrPredicateUnreadable = errors.New("could not be read as a simple predicate")

// PredicateRelation names the one table a predicate filters, as the
// query names it: Schema and Table exactly as PostgreSQL stores them,
// since the query quotes both. A qualified column reference in the
// predicate must be qualified with this table, or this schema and table.
//
// Columns, when not nil, holds the names of the table's columns as
// PostgreSQL stores them, and a qualified name must then end in one of
// them: PostgreSQL reads t.f, for an f that is not a column of t, as the
// call f(t), so t.row_to_json is row_to_json(t). With Columns nil, which
// suits a caller that has not looked the table up, that is not checked.
type PredicateRelation struct {
	Schema  string
	Table   string
	Columns map[string]bool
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
// numeric, date and time, network, text search, range, and array and
// JSON functions that compute a value from their arguments alone. None
// reads a table, a file or the server's configuration, runs a query, or
// waits; the text search functions look up a text search configuration,
// which is all of the catalogs they read. format is left out because its
// %I and %L conversions build SQL text, width_bucket and jsonb_exists
// because a filter does not need them, and repeat, lpad, rpad, replace
// and regexp_replace because each can multiply the length of its input,
// and nested they build a value that exhausts the server's memory from a
// filter of a few dozen characters. The string functions that remain
// return at most the total length of their arguments.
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
	"concat": catalogFunction, "concat_ws": catalogFunction,
	"starts_with": catalogFunction, "split_part": catalogFunction,
	"reverse": catalogFunction, "initcap": catalogFunction,
	"md5":         catalogFunction,
	"regexp_like": catalogFunction, "regexp_match": catalogFunction,
	"regexp_count": catalogFunction,
	"translate":    catalogFunction, "overlay": catalogFunction,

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
	"overlaps": catalogFunction, "date": catalogFunction,
	"timezone": catalogFunction,

	// Network address functions.
	"host": catalogFunction, "masklen": catalogFunction,
	"family": catalogFunction, "network": catalogFunction,
	"broadcast": catalogFunction,

	// Text search functions.
	"to_tsvector": catalogFunction, "to_tsquery": catalogFunction,
	"plainto_tsquery": catalogFunction, "phraseto_tsquery": catalogFunction,
	"websearch_to_tsquery": catalogFunction,

	// Range constructors.
	"int4range": catalogFunction, "int8range": catalogFunction,
	"numrange": catalogFunction, "tsrange": catalogFunction,
	"tstzrange": catalogFunction, "daterange": catalogFunction,

	// Array and JSON functions.
	"array_length": catalogFunction, "cardinality": catalogFunction,
	"array_position": catalogFunction, "array_to_string": catalogFunction,
	"jsonb_typeof": catalogFunction, "json_typeof": catalogFunction,
	"jsonb_array_length": catalogFunction, "json_array_length": catalogFunction,
	"jsonb_path_exists": catalogFunction, "jsonb_path_match": catalogFunction,
	"jsonb_extract_path_text": catalogFunction,
	"json_extract_path_text":  catalogFunction,

	// Type conversion.
	"cast": grammarFunction,
}

// allowedTypeKind says how a name on allowedPredicateTypes may be
// written.
type allowedTypeKind int

const (
	// catalogType is a type in pg_catalog, which may be written unquoted,
	// quoted or qualified with pg_catalog, and as its array type with a
	// leading underscore (_int4). A database test checks every such name,
	// and its array, against pg_type.
	catalogType allowedTypeKind = iota + 1
	// grammarType is a keyword that PostgreSQL's grammar maps to a
	// pg_catalog type (INTEGER, DOUBLE PRECISION and so on), which only
	// the unquoted, unqualified spelling means: quoted or qualified, it
	// names a type of that name, which pg_catalog does not have.
	grammarType
)

// allowedPredicateTypes holds every type a predicate may name, by its
// name in lower case, after :: or AS inside CAST, or before a literal
// (date '2024-01-01'): the built-in boolean, numeric, character, date
// and time, JSON, UUID, binary, network, text search, bit string, range
// and multirange types. None reads the catalogs or a table to read or
// print a value. Any of them may be followed by [] or ARRAY, which the
// grammar reads as their array type. name is left out because a filter
// does not need it, and xml because its input can resolve entities.
var allowedPredicateTypes = map[string]allowedTypeKind{
	// Boolean and numeric types. DOUBLE is a type only before PRECISION.
	"bool": catalogType, "boolean": grammarType,
	"int2": catalogType, "smallint": grammarType,
	"int4": catalogType, "int": grammarType, "integer": grammarType,
	"int8": catalogType, "bigint": grammarType,
	"float4": catalogType, "real": grammarType,
	"float8": catalogType, "float": grammarType, "double": grammarType,
	"numeric": catalogType, "decimal": grammarType,
	"money": catalogType,

	// Character types. NATIONAL is a type only before CHARACTER or CHAR.
	"text": catalogType, "varchar": catalogType, "bpchar": catalogType,
	"character": grammarType, "char": grammarType,
	"nchar": grammarType, "national": grammarType,

	// Date and time types.
	"date": catalogType, "time": catalogType, "timetz": catalogType,
	"timestamp": catalogType, "timestamptz": catalogType,
	"interval": catalogType,

	// JSON, UUID, binary, network, text search and bit string types.
	"json": catalogType, "jsonb": catalogType, "jsonpath": catalogType,
	"uuid": catalogType, "bytea": catalogType,
	"inet": catalogType, "cidr": catalogType,
	"macaddr": catalogType, "macaddr8": catalogType,
	"tsvector": catalogType, "tsquery": catalogType,
	"bit": catalogType, "varbit": catalogType,

	// Range and multirange types.
	"int4range": catalogType, "int8range": catalogType,
	"numrange": catalogType, "tsrange": catalogType,
	"tstzrange": catalogType, "daterange": catalogType,
	"int4multirange": catalogType, "int8multirange": catalogType,
	"nummultirange": catalogType, "tsmultirange": catalogType,
	"tstzmultirange": catalogType, "datemultirange": catalogType,
}

// intervalFields are the fields that may follow INTERVAL, as in
// ::interval day to second(3) or interval '1' hour.
var intervalFields = map[string]bool{
	"year": true, "month": true, "day": true,
	"hour": true, "minute": true, "second": true,
}

// nonCallKeywords are the unquoted keywords that an opening parenthesis
// may follow without the two making a call: a parenthesised operand of
// AND, OR, NOT, IN, ANY, ALL, SOME, BETWEEN, IS DISTINCT FROM, CASE and
// the rest, and the ARRAY(...) and ROW(...) constructors. Every one is a
// reserved word or one that cannot name a function or a type, so none
// of them can be a call or a typed literal written unquoted.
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

// infixOperatorWords are the keywords that are an operator between two
// operands, as in x LIKE ('a' || '%'), but can also name a function or
// a type, as in like(a, b). One is the operator only after an operand
// (see endsOperand), or after NOT after one.
var infixOperatorWords = map[string]bool{
	"like": true, "ilike": true, "similar": true, "escape": true,
}

// operandTakingWords are the unquoted words, besides nonCallKeywords and
// infixOperatorWords, that an operand follows, and so do not end one:
// IS, OVERLAPS, AT TIME ZONE, COLLATE, OPERATOR and OF.
var operandTakingWords = map[string]bool{
	"is": true, "overlaps": true, "at": true, "zone": true,
	"collate": true, "operator": true, "of": true,
}

// oidAliasTypes are the types whose input or output looks a name up in
// the catalogs: the OID alias types (regclass and the rest), which turn
// an OID into an object's name and back, and aclitem, whose input looks
// up role names. A cast to one, a literal of one or a column read as one
// would read the catalogs, so a predicate may not name any of them, or
// their array types (_regclass), anywhere. The type allow-list refuses
// them as well; this names them in the error, and refuses them where a
// name is not read as a type.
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
//   - a type not on allowedPredicateTypes after :: or AS inside CAST, or
//     before a literal, and a name from oidAliasTypes anywhere;
//   - a qualified name that is not a column of rel (rel.Table.col or
//     rel.Schema.rel.Table.col, with col one of rel.Columns when that is
//     set), a type or a collation qualified with pg_catalog, or a call
//     qualified with pg_catalog, and any other dot, since PostgreSQL
//     reads arg.func, and (expr).func, as func(arg);
//   - a number with an identifier character, $ or quote glued to it,
//     other than a hexadecimal, octal or binary integer (0x1F).
//
// Text inside string literals, quoted identifiers, dollar quotes and
// comments is never read as a keyword or a name, so name = 'select' and
// "select" = 1 are predicates. A keyword written after a dot that
// follows a name is a column label (t.order), as PostgreSQL's grammar
// reads it, and is allowed.
//
// A name followed by an opening parenthesis is a call unless it is a
// keyword from nonCallKeywords, an operator from infixOperatorWords
// after an operand, or a type name, whose parenthesis holds its
// modifier (numeric(10,2), character varying(20)). A function or type
// name is matched as PostgreSQL resolves it (see callToken.exact), so
// U&"\006Cower" is lower, whilst "LOWER" is a different function and is
// refused.
//
// It fails closed, returning ErrPredicateUnreadable, when it cannot
// tokenise sql (see tokenizeForCalls) or the parentheses do not balance.
func CheckPredicate(sql string, reading StringReading, rel PredicateRelation) error {
	tokens, ok := tokenizeForCalls(sql, reading)
	if !ok {
		return ErrPredicateUnreadable
	}
	consumed := make([]bool, len(tokens))
	for k, tok := range tokens {
		if !tok.glued {
			continue
		}
		if !tok.radix {
			return errors.New("contains a number with a letter, underscore, $ or quote " +
				"directly after it, which is not allowed; put a space after the number")
		}
		// The digits of 0x1F, which the tokeniser reads as a word glued
		// to the 0, are part of the number.
		consumed[k+1] = true
	}
	inCast, match, ok := matchParentheses(tokens)
	if !ok {
		return ErrPredicateUnreadable
	}

	p := predicateChecker{tokens: tokens, inCast: inCast, match: match, rel: rel,
		chainDot: make([]bool, len(tokens)), consumed: consumed}
	depth := 0
	for k, tok := range tokens {
		if p.consumed[k] {
			continue
		}
		switch tok.kind {
		case openParenToken:
			depth++
		case closeParenToken:
			depth--
		case typeCastToken:
			if err := p.checkTypeAt(k + 1); err != nil {
				return err
			}
		case dotToken:
			if !p.chainDot[k] {
				return errors.New("contains a field selection (a dot after an expression), " +
					"which is not allowed")
			}
		case nameToken:
			if k > 0 && tokens[k-1].kind == dotToken {
				continue // checked with the name that starts its chain
			}
			if err := p.checkName(k, depth); err != nil {
				return err
			}
		}
	}
	return nil
}

// matchParentheses reports, for each token, whether the innermost
// parenthesis open around it is the argument list of CAST, and for each
// opening parenthesis the index of the one that closes it, and whether
// the parentheses balance.
func matchParentheses(tokens []callToken) (inCast []bool, match []int, ok bool) {
	inCast = make([]bool, len(tokens))
	match = make([]int, len(tokens))
	var open []int
	for k, tok := range tokens {
		switch tok.kind {
		case openParenToken:
			open = append(open, k)
		case closeParenToken:
			if len(open) == 0 {
				return nil, nil, false
			}
			match[open[len(open)-1]] = k
			open = open[:len(open)-1]
		}
		if len(open) > 0 {
			first := open[len(open)-1]
			inCast[k] = first > 0 && isExactKeyword(tokens[first-1], "cast")
		}
	}
	return inCast, match, len(open) == 0
}

// isExactKeyword reports whether tok is the unquoted word keyword,
// matched as PostgreSQL matches keywords, folding ASCII letters only. A
// check that allows something on a keyword uses it rather than
// callToken.isKeyword, whose wider folding suits a check that refuses.
func isExactKeyword(tok callToken, keyword string) bool {
	return tok.kind == nameToken && !tok.quoted && tok.exact == keyword
}

// predicateChecker holds what CheckPredicate's checks of each name
// share.
type predicateChecker struct {
	tokens []callToken
	inCast []bool
	// match holds, for each opening parenthesis, the index of the one
	// that closes it.
	match []int
	rel   PredicateRelation
	// chainDot marks each dot that joins two names of a chain checked
	// so far; any other dot is a field selection.
	chainDot []bool
	// consumed marks the names and dots of a type, a collation or a
	// number that has been checked as such, and is not checked again.
	consumed []bool
}

// checkName checks the chain of names that starts at the name tokens[k],
// at the given parenthesis depth, and the type or collation it may
// introduce.
func (p *predicateChecker) checkName(k, depth int) error {
	tok := p.tokens[k]
	if err := checkPredicateWord(tok, false, depth); err != nil {
		return err
	}
	if typed, err := p.checkTypedLiteral(k); typed || err != nil {
		return err
	}
	if err := p.checkChain(k, depth); err != nil {
		return err
	}
	switch {
	case isExactKeyword(tok, "as") && p.inCast[k]:
		return p.checkTypeAt(k + 1)
	case isExactKeyword(tok, "collate"):
		return p.checkCollationAt(k + 1)
	}
	return nil
}

// chainEnd returns the index of the last name of the chain of dotted
// names that starts at the name tokens[start]: a, a.b or a.b.c.
func (p *predicateChecker) chainEnd(start int) int {
	end := start
	for end+2 < len(p.tokens) && p.tokens[end+1].kind == dotToken &&
		p.tokens[end+2].kind == nameToken {
		end += 2
	}
	return end
}

// checkChain checks the chain of dotted names that starts at the name
// tokens[start], at the given parenthesis depth, as a column, a call or
// a keyword.
func (p *predicateChecker) checkChain(start, depth int) error {
	tokens := p.tokens
	end := p.chainEnd(start)
	var names []callToken
	for k := start; k <= end; k += 2 {
		names = append(names, tokens[k])
		if k < end {
			p.chainDot[k+1] = true
		}
	}

	for i, tok := range names {
		if err := checkPredicateWord(tok, i > 0, depth); err != nil {
			return err
		}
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
		if p.rel.Columns != nil && !p.rel.Columns[names[len(names)-1].exact] {
			return errors.New("qualifies a name that is not a column of the named table, " +
				"which PostgreSQL would read as a call, and is not allowed")
		}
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

// errTypeNotAllowed is the error for a type that is not on
// allowedPredicateTypes, or is qualified with a schema other than
// pg_catalog. It does not name the type, so that the caller's text is
// never echoed.
var errTypeNotAllowed = errors.New("names a type that count_rows does not allow")

// checkPredicateWord checks one name of a chain for a rejected keyword
// or an OID alias type. label is set for a name after a dot, which the
// grammar reads as a column label even when it is spelled as a keyword.
func checkPredicateWord(tok callToken, label bool, depth int) error {
	if err := checkOIDAliasType(tok); err != nil {
		return err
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

// checkOIDAliasType refuses a name from oidAliasTypes, or the name of
// its array type, which is the same name after one or more underscores.
func checkOIDAliasType(tok callToken) error {
	if base := strings.TrimLeft(tok.text, "_"); oidAliasTypes[base] {
		return fmt.Errorf("names the %s type, which reads the catalogs", base)
	}
	return nil
}

// checkCall checks the unqualified name at tokens[k], which an opening
// parenthesis follows.
func (p *predicateChecker) checkCall(k int) error {
	tok := p.tokens[k]
	if !tok.quoted && (nonCallKeywords[tok.exact] || p.isZoneOfTimeZone(k)) ||
		p.isInfixOperator(k) {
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

// isZoneOfTimeZone reports whether tokens[k] is the ZONE of AT TIME ZONE,
// which an operand follows. ZONE can name a function or a type, TIME
// cannot.
func (p *predicateChecker) isZoneOfTimeZone(k int) bool {
	return isExactKeyword(p.tokens[k], "zone") && k > 0 && isExactKeyword(p.tokens[k-1], "time")
}

// isInfixOperator reports whether tokens[k] is a word from
// infixOperatorWords used as the operator: after an operand, or after
// NOT after one (x NOT LIKE y).
func (p *predicateChecker) isInfixOperator(k int) bool {
	tok := p.tokens[k]
	if tok.quoted || !infixOperatorWords[tok.exact] {
		return false
	}
	prev := k - 1
	if prev >= 0 && tok.exact != "escape" && isExactKeyword(p.tokens[prev], "not") {
		prev--
	}
	return prev >= 0 && p.endsOperand(prev)
}

// endsOperand reports whether tokens[k] can be the last token of an
// operand: a closing parenthesis or bracket, a constant, or a name that
// is not a keyword an operand follows. Anything it is unsure of counts
// as not ending one, which makes a word after it a call or a type, and
// so checked.
func (p *predicateChecker) endsOperand(k int) bool {
	tok := p.tokens[k]
	switch tok.kind {
	case closeParenToken:
		return true
	case otherToken:
		return tok.literal || tok.number || tok.text == "]"
	case nameToken:
		if tok.quoted || p.consumed[k] {
			return true
		}
		return !nonCallKeywords[tok.exact] && !infixOperatorWords[tok.exact] &&
			!operandTakingWords[tok.exact]
	}
	return false
}

// wordAt reports whether tokens[k] is one of the unquoted words given.
func (p *predicateChecker) wordAt(k int, words ...string) bool {
	if k >= len(p.tokens) {
		return false
	}
	for _, word := range words {
		if isExactKeyword(p.tokens[k], word) {
			return true
		}
	}
	return false
}

// parenthesisAt reports whether tokens[k] is an opening parenthesis.
func (p *predicateChecker) parenthesisAt(k int) bool {
	return k < len(p.tokens) && p.tokens[k].kind == openParenToken
}

// typeAt reads the type name that starts at the name tokens[k], as the
// grammar reads one: a name, or pg_catalog and a name; the words after
// it in a type of several words (double precision, character varying,
// time with time zone); its modifier in parentheses; and an interval's
// fields (interval day to second(3)). It returns the index of the type's
// last token, which is the closing parenthesis of a modifier, whether
// interval fields may follow a literal after it, and errTypeNotAllowed,
// or the error for an OID alias type, when the type is not allowed. The
// extent is read whether or not the type is allowed, so that a caller
// can see whether a literal follows it.
func (p *predicateChecker) typeAt(k int) (end int, fieldsMayFollow bool, err error) {
	tokens := p.tokens
	end = p.chainEnd(k)
	for i := k; i <= end; i += 2 {
		if err := checkOIDAliasType(tokens[i]); err != nil {
			return end, false, err
		}
	}
	qualified := end > k
	if qualified && (end != k+2 || tokens[k].exact != "pg_catalog") {
		err = errTypeNotAllowed
	}
	base := tokens[end]
	// Only the unquoted, unqualified spelling is a keyword to the
	// grammar, and so only that spelling has the forms of several words.
	keyword := !base.quoted && !qualified
	name := base.exact
	kind := allowedPredicateTypes[name]
	if kind == 0 && strings.HasPrefix(name, "_") && allowedPredicateTypes[name[1:]] == catalogType {
		kind = catalogType // the array type, as in _int4
	}
	if keyword {
		switch name {
		case "double":
			if !p.wordAt(end+1, "precision") {
				kind = 0
				break
			}
			end++
		case "national":
			if !p.wordAt(end+1, "character", "char") {
				kind = 0
				break
			}
			end++
			if p.wordAt(end+1, "varying") {
				end++
			}
		case "character", "char", "nchar", "bit":
			if p.wordAt(end+1, "varying") {
				end++
			}
		}
	}
	if err == nil && kind != catalogType && (kind != grammarType || !keyword) {
		err = errTypeNotAllowed
	}
	modifier := p.parenthesisAt(end + 1)
	if modifier {
		end = p.match[end+1]
	}
	if keyword {
		switch name {
		case "time", "timestamp":
			if p.wordAt(end+1, "with", "without") && p.wordAt(end+2, "time") &&
				p.wordAt(end+3, "zone") {
				end += 3
			}
		case "interval":
			if !modifier {
				fieldsMayFollow = true
				end = p.intervalFieldsEnd(end)
			}
		}
	}
	return end, fieldsMayFollow, err
}

// intervalFieldsEnd returns the index of the last token of the interval
// fields after tokens[end] (day, hour to minute, second(3)), or end when
// none follow.
func (p *predicateChecker) intervalFieldsEnd(end int) int {
	if !p.fieldAt(end + 1) {
		return end
	}
	end++
	if p.wordAt(end+1, "to") && p.fieldAt(end+2) {
		end += 2
	}
	if isExactKeyword(p.tokens[end], "second") && p.parenthesisAt(end+1) {
		end = p.match[end+1]
	}
	return end
}

// fieldAt reports whether tokens[k] is an unquoted interval field.
func (p *predicateChecker) fieldAt(k int) bool {
	return k < len(p.tokens) && p.tokens[k].kind == nameToken && !p.tokens[k].quoted &&
		intervalFields[p.tokens[k].exact]
}

// consume marks the names and dots of tokens[start..end] that are
// outside any parenthesis opened within that range as checked. A
// modifier's parentheses and what they hold are left to be checked as
// any other tokens are.
func (p *predicateChecker) consume(start, end int) {
	depth := 0
	for k := start; k <= end; k++ {
		switch p.tokens[k].kind {
		case openParenToken:
			depth++
		case closeParenToken:
			depth--
		case nameToken, dotToken:
			if depth == 0 {
				p.consumed[k] = true
			}
		}
	}
}

// checkTypeAt checks the type name that :: or AS inside CAST puts at
// tokens[k].
func (p *predicateChecker) checkTypeAt(k int) error {
	if k >= len(p.tokens) || p.tokens[k].kind != nameToken {
		return errors.New("contains a cast that no type name follows, which is not allowed")
	}
	end, _, err := p.typeAt(k)
	if err != nil {
		return err
	}
	p.consume(k, end)
	return nil
}

// checkTypedLiteral reports whether the name tokens[k] starts a typed
// literal, a type name before a string constant (date '2024-01-01',
// interval '1' day), and if so checks the type, returning its error. A
// keyword or operator that a constant may follow does not start one.
func (p *predicateChecker) checkTypedLiteral(k int) (bool, error) {
	tok := p.tokens[k]
	if !tok.quoted && (nonCallKeywords[tok.exact] || p.isZoneOfTimeZone(k)) ||
		p.isInfixOperator(k) {
		return false, nil
	}
	end, fieldsMayFollow, err := p.typeAt(k)
	literal := end + 1
	if literal >= len(p.tokens) || !p.tokens[literal].literal {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	p.consume(k, end)
	if fieldsMayFollow {
		p.consume(literal+1, p.intervalFieldsEnd(literal))
	}
	return true, nil
}

// checkCollationAt checks the collation name that COLLATE puts at
// tokens[k]: a name, or pg_catalog and a name, as in COLLATE "C" or
// COLLATE pg_catalog."default".
func (p *predicateChecker) checkCollationAt(k int) error {
	if k >= len(p.tokens) || p.tokens[k].kind != nameToken {
		return nil // a syntax error, which the server reports
	}
	end := p.chainEnd(k)
	if end > k && (end != k+2 || p.tokens[k].exact != "pg_catalog") {
		return errors.New("names a collation qualified with a schema other than pg_catalog, " +
			"which is not allowed")
	}
	if p.parenthesisAt(end + 1) {
		return errFunctionNotAllowed
	}
	p.consume(k, end)
	return nil
}
