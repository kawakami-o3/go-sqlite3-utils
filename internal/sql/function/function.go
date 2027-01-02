// Package function lists the SQL functions of sqlite3.
package function

import (
	"slices"
	"strconv"
	"strings"
)

// The functions of sqlite3's standard build, as pragma_function_list names
// them: name/arguments, where -1 is any number, -3 one or more and -4 two
// or more. Those that cannot be run yet are known for the errors sqlite3
// reports in a call, and for the statement to be refused after them.
const (
	scalarFuncs = "" +
		"->/2 ->>/2 abs/1 acos/1 acosh/1 asin/1 asinh/1 atan/1 atan2/2 atanh/1 ceil/1 ceiling/1 " +
		"changes/0 char/-1 coalesce/-4 concat/-3 concat_ws/-4 cos/1 cosh/1 current_date/0 " +
		"current_time/0 current_timestamp/0 date/-1 datetime/-1 degrees/1 exp/1 floor/1 format/-1 " +
		"glob/2 hex/1 if/-4 ifnull/2 iif/-4 instr/2 json/1 json_array/-1 json_array_insert/-1 " +
		"json_array_length/1 json_array_length/2 json_error_position/1 json_extract/-1 " +
		"json_insert/-1 json_object/-1 json_patch/2 json_pretty/1 json_pretty/2 json_quote/1 " +
		"json_remove/-1 json_replace/-1 json_set/-1 json_type/1 json_type/2 json_valid/1 " +
		"json_valid/2 jsonb/1 jsonb_array/-1 jsonb_array_insert/-1 jsonb_extract/-1 " +
		"jsonb_insert/-1 jsonb_object/-1 jsonb_patch/2 jsonb_remove/-1 jsonb_replace/-1 " +
		"jsonb_set/-1 julianday/-1 last_insert_rowid/0 length/1 like/2 like/3 likelihood/2 " +
		"likely/1 ln/1 log/1 log/2 log10/1 log2/1 lower/1 ltrim/1 ltrim/2 max/-3 min/-3 mod/2 " +
		"nullif/2 octet_length/1 pi/0 pow/2 power/2 printf/-1 quote/1 radians/1 random/0 " +
		"randomblob/1 replace/3 round/1 round/2 rtrim/1 rtrim/2 sign/1 sin/1 sinh/1 " +
		"sqlite_compileoption_get/1 sqlite_compileoption_used/1 sqlite_offset/1 " +
		"sqlite_source_id/0 sqlite_version/0 sqrt/1 strftime/-1 substr/2 substr/3 substring/2 " +
		"substring/3 subtype/1 tan/1 tanh/1 time/-1 timediff/2 total_changes/0 trim/1 trim/2 " +
		"trunc/1 typeof/1 unhex/1 unhex/2 unicode/1 unistr/1 unistr_quote/1 unixepoch/-1 " +
		"unknown/-1 unlikely/1 upper/1 zeroblob/1"
	aggregateFuncs = "" +
		"avg/1 count/0 count/1 group_concat/1 group_concat/2 json_group_array/1 " +
		"json_group_object/2 jsonb_group_array/1 jsonb_group_object/2 max/1 min/1 string_agg/2 " +
		"sum/1 total/1"
	// windowFuncs need an OVER clause (SQLITE_FUNC_WINDOW).
	windowFuncs = "" +
		"cume_dist/0 dense_rank/0 first_value/1 lag/1 lag/2 lag/3 last_value/1 lead/1 lead/2 " +
		"lead/3 nth_value/2 ntile/1 percent_rank/0 rank/0 row_number/0"
	// directFuncs may not be used in a view (SQLITE_DIRECTONLY).
	directFuncs = "" +
		"load_extension/1 load_extension/2 sqlite_log/2"
	// internalFuncs exist for ALTER TABLE alone: called with the right
	// number of arguments, they do not exist (SQLITE_FUNC_INTERNAL).
	internalFuncs = "sqlite_rename_column/9 sqlite_rename_table/7 sqlite_rename_test/7 sqlite_drop_column/3 " +
		"sqlite_rename_quotefix/2 sqlite_drop_constraint/2 sqlite_fail/2 sqlite_add_constraint/3 sqlite_find_constraint/2"
	// unsafeFuncs are aggregates that may be used in a view only with
	// trusted_schema on, which is off in the shell and on in the library.
	unsafeFuncs = "median/1 percentile_cont/2 percentile_disc/2 percentile/2"
	// varyingFuncs are the scalar functions whose value may differ from
	// one call to the next with the same arguments (neither
	// SQLITE_FUNC_CONSTANT nor SQLITE_FUNC_SLOCHNG).
	varyingFuncs = "changes last_insert_rowid random randomblob total_changes"
	// slowFuncs keep their value for one statement only
	// (SQLITE_FUNC_SLOCHNG without SQLITE_FUNC_CONSTANT).
	slowFuncs = "current_date current_time current_timestamp sqlite_compileoption_get " +
		"sqlite_compileoption_used sqlite_source_id sqlite_version"
	// subtypeFuncs may give their result a subtype (SQLITE_RESULT_SUBTYPE).
	subtypeFuncs = "-> json json_array json_array_insert json_extract json_group_array json_group_object " +
		"json_insert json_object json_patch json_quote json_remove json_replace json_set jsonb_array " +
		"jsonb_group_array jsonb_group_object jsonb_object"
	// subtypeReaders use the subtypes of their arguments (SQLITE_SUBTYPE).
	subtypeReaders = "json_array json_array_insert json_group_array json_group_object json_insert json_object " +
		"json_quote json_replace json_set jsonb_array jsonb_array_insert jsonb_group_array jsonb_group_object " +
		"jsonb_insert jsonb_object jsonb_replace jsonb_set subtype"
	// shellFuncs are not of the library, but the shell or an extension
	// built with it: a call is neither known to fail nor to work.
	shellFuncs = "base64 base85 decimal decimal_add decimal_cmp decimal_exp decimal_mul decimal_pow2 " +
		"decimal_sub decimal_sum diskused dtostr edit fts3_tokenizer ieee754 ieee754_exponent " +
		"ieee754_from_blob ieee754_from_int ieee754_inc ieee754_mantissa ieee754_to_blob " +
		"ieee754_to_int is_base85 lsmode match matchinfo offsets optimize readfile realpath " +
		"regexp regexpi rtreecheck rtreedepth rtreenode sha1 sha1_query sha1b sha3 sha3_agg " +
		"sha3_query shell_add_schema shell_complete_sql shell_format_schema shell_module_schema " +
		"shell_prompt_test shell_putsnl shell_temp_filename snippet sqlar_compress " +
		"sqlar_uncompress stmtrand strdup strtod usleep writefile zipfile zipfile_cds"
)

// Kind is what a function may be used for.
type Kind int

const (
	Scalar Kind = iota
	Aggregate
	Window
	Direct
	Internal
	Unsafe
	Shell
)

// Def is a function with a number of arguments.
type Def struct {
	NArg int // as in the lists
	Kind Kind
}

var defs = func() map[string][]Def {
	m := map[string][]Def{}
	for kind, list := range []string{scalarFuncs, aggregateFuncs, windowFuncs, directFuncs, internalFuncs, unsafeFuncs, shellFuncs} {
		for _, f := range strings.Fields(list) {
			name, arg, _ := strings.Cut(f, "/")
			n, _ := strconv.Atoi(arg)
			m[name] = append(m[name], Def{n, Kind(kind)})
		}
	}
	return m
}()

// Find is sqlite3FindFunction: the function called name that takes
// n arguments. ok is false if there is none; exists is whether there is one
// with another number of arguments.
func Find(name string, n int) (def Def, ok, exists bool) {
	list := defs[fold(name)]
	for _, d := range list {
		switch {
		case d.NArg == n, d.Kind == Shell:
			return d, true, true
		case d.NArg == -1, d.NArg < -2 && n >= -2-d.NArg:
			def, ok = d, true
		}
	}
	return def, ok, len(list) > 0
}

// Constant reports whether a call of the function called name with n
// arguments is constant when those are (exprNodeIsConstantFunction).
func Constant(name string, n int) bool {
	def, ok, _ := Find(name, n)
	return ok && def.Kind == Scalar && !slices.Contains(strings.Fields(varyingFuncs), fold(name))
}

// Deterministic reports whether a call of the function called name with n
// arguments may be stored in an index or a generated column
// (SQLITE_FUNC_CONSTANT).
func Deterministic(name string, n int) bool {
	return Constant(name, n) && !slices.Contains(strings.Fields(slowFuncs), fold(name))
}

// ResultSubtype reports whether the result of the function called name may have
// a subtype.
func ResultSubtype(name string) bool {
	return slices.Contains(strings.Fields(subtypeFuncs), fold(name))
}

// ReadsSubtype reports whether the function called name uses the subtypes of its
// arguments.
func ReadsSubtype(name string) bool {
	return slices.Contains(strings.Fields(subtypeReaders), fold(name))
}

// fold is parse.FoldName.
func fold(name string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, name)
}
