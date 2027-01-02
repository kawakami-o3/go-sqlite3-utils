package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

var (
	dateFrom  = flag.Int("datefrom", 0, "first seed of TestDateRandom")
	dateSeeds = flag.Int("dateseeds", 4, "number of seeds of TestDateRandom")
)

var timeValues = []string{
	"'2024-02-29'", "'2023-02-29'", "'2023-02-31'", "'2024-12-31 23:59:59.999'", "'2024-01-01T00:00'", "'2024-06-15 12:34:56.789'", "'2024-06-15 12:34:56.7895'", "'2024-06-15 12:34:56.99999'", "'2024-06-15 12:34:56.9996'", "'2024-06-15   T 12:34'", "'2024-06-15 24:00'", "'2024-12-31 24:00:00.0'", "'2024-12-31 24:00:01'", "'24:00'", "'12:34'", "'12:34:56.123456789'", "'23:59:60'", "'25:00'", "'12:5'",
	"'2024-06-15 12:34+09:00'", "'2024-06-15 12:34:56 -05:30'", "'2024-06-15 12:34Z'", "'2024-06-15 12:34 z  '", "'2024-06-15 12:34+00:00'", "'2024-06-15 12:34+14:59'", "'2024-06-15 12:34+15:00'", "'2024-06-15 12:34 +9:00'", "'2024-06-15 12:34Z1'", "'01:00+02:00'", "'24:00+01:00'", "'2024-12-31 24:00-01:00'", "'2024-06-15 12:34+09:00x'",
	"'0000-01-01'", "'-0001-12-31'", "'-4713-11-24 12:00'", "'-4713-11-24 11:59:59'", "'-4714-01-01'", "'9999-12-31 23:59:59.999'", "'9999-12-31 23:59:59'", "'9999-12-31 24:00'", "'0099-02-28'", "'1582-10-10'", "'1900-02-29'", "'2000-02-29'", "'1969-12-31 23:59:59'", "'1970-01-01'", "'2037-12-31 23:59:59'", "'2038-01-19 03:14:08'", "'2100-07-01 12:00'", "'1800-07-01 12:00'",
	"'2024-00-10'", "'2024-13-10'", "'2024-04-32'", "'2024-04-31'", "'2024-4-1'", "'24-04-01'", "'2024-04-01x'", "' 2024-04-01'", "'2024-04-01 '", "'2024-04-01 12'", "'+2024-04-01'", "'2024/04/01'",
	"0", "2460310.5", "'2460310.5'", "' 2460310.5 '", "2460310", "5373484.4999999", "5373484.5", "5373485", "-1", "-0.5", "1e10", "1718454896", "1718454896.789", "'1718454896'", "-1718454896", "253402300799", "253402300799.999", "253402300800", "-210866760000", "-210866760001", "1e300", "9e999", "-9e999", "NULL", "''", "'abc'", "'now '", "x'323032342d30322d3239'", "'2024-02-29' || char(0) || 'x'", "x'00'",
}

var timeModifiers = []string{
	"auto", "AUTO", "julianday", "unixepoch", "UnixEpoch", "ceiling", "floor", "subsec", "subsecond", "start of day", "start of month", "start of year", "start of week", "Start Of Month", "start of  day", "start of days", "end of day", "end of month", "end of year", "end of week",
	"weekday 0", "weekday 1", "weekday 3", "weekday 6", "weekday 7", "weekday -1", "weekday -0", "weekday -6", "weekday 1.5", "weekday 2.0", "weekday", "weekday x", "weekday  4 ", "weekday 1e0", "weekday 20e-1",
	"+1 day", "-1 days", "1 DAY", "1day", "+ 1 day", "1.5 days", "-0.25 day", "0.0001 seconds", "-0.0006 seconds", "1 second", "59.9995 seconds", "-3600 seconds", "1 minute", "-90 minutes", "1.5 hours", "-25 hour", "1 month", "-1 month", "11 months", "12 months", "-12 months", "-13 months", "1.5 months", "-2.5 months", "120000 months", "176546 months", "-176546 months", "-176545 months", "1 year", "-1 year", "4 years", "1.25 years", "-1.25 years", "14713 years", "-14712 years", "5373485 days", "5373484 days", "-5373484 days", "1 week", "1 dayss", "1 da", "1 s", "1e2 days", "1e days", "0x10 days", "+1", "1 ", "1    day", "1 day ", "464270000000000 seconds", "1e15 seconds",
	"+01:00", "-01:00", "01:30", "+00:00:01.5", "-00:00:01.5", "+24:00", "+24:01", "-23:59:59.999", "+1:00", "12:34:56", "+01:00+02:00", "+01:00Z", "+01:00 x",
	"+0001-00-00", "-0001-00-00", "+0000-01-00", "-0000-01-00", "+0000-11-30", "-0000-11-30", "+0000-12-00", "+0000-00-31", "0001-00-00", "+0001-02-03 04:05", "-0001-02-03 04:05:06.789", "+0001-02-03 24:00", "+0001-02-03x", "+0001-02-03  04:05", "+0001-02-03 04", "+00001-02-03", "-00001-02-03 04:05", "+14712-00-00", "+9999-11-30 23:59:59.999", "+0000-01-00 +04:05", "+001-02-03", "+000001-02-03",
	"", " ", "nosuch", "now", "1", "day", "+", "-", "+-1 day", "utcx", "local", "é", "wee\u212aday 1",
}

var timeFunctions = []string{
	"date(%s)", "time(%s)", "datetime(%s)", "julianday(%s)", "unixepoch(%s)", "strftime('%%d|%%e|%%f|%%F|%%G|%%g|%%H|%%k|%%I|%%l|%%j|%%J|%%m|%%M|%%p|%%P|%%R|%%s|%%S|%%T|%%u|%%w|%%U|%%V|%%W|%%Y|%%%%', %s)",
}

// allTimes selects every function of args, a list of SQL values.
func allTimes(args string) string {
	var out []string
	for _, f := range timeFunctions {
		out = append(out, fmt.Sprintf(f, args))
	}
	return strings.Join(out, ", ")
}

func quoted(list []string) string {
	return "('" + strings.Join(list, "'), ('") + "')"
}

func dateSetup() string {
	return scalarSetup + "CREATE TABLE tv(v); CREATE TABLE tm(m);\nINSERT INTO tv VALUES (" + strings.Join(timeValues, "), (") + ");\nINSERT INTO tm VALUES " + quoted(timeModifiers) + ";\n" +
		"CREATE TABLE days(d); WITH RECURSIVE c(x) AS (SELECT 1721059.5 UNION ALL SELECT x + 97.13 FROM c WHERE x < 2500000) INSERT INTO days SELECT x FROM c;\n"
}

// TestDate compares the date and time functions.
func TestDate(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	comparePlans(t, dateSetup(), []string{
		"SELECT quote(v), " + allTimes("v") + " FROM tv",
		"SELECT quote(v), m, " + allTimes("v, m") + " FROM tv, tm",
		"SELECT quote(v), m, " + allTimes("v, 'auto', m, 'subsec'") + " FROM tv, tm WHERE tv.rowid % 3 = 0",
		"SELECT quote(v), m, " + allTimes("v, '+1 month', m") + " FROM tv, tm WHERE tv.rowid % 3 = 1",
		"SELECT quote(v), m, " + allTimes("v, m, 'floor'") + " FROM tv, tm WHERE tv.rowid % 3 = 2",
		"SELECT d, " + allTimes("d") + " FROM days",
		"SELECT quote(a.v), quote(b.v), timediff(a.v, b.v) FROM tv AS a, tv AS b",
		"SELECT date(), 1 FROM t LIMIT 0", "SELECT strftime(), strftime(NULL), strftime(NULL, 1), strftime('', 1), typeof(strftime('', 1)), strftime('a%', 1), strftime('%y', 1), strftime('é%Y%%', 1), strftime('%Y' || char(0) || '%q', 1), strftime(5, 1), strftime(x'2559', 1)",
		"SELECT date('2024-01-01', NULL), date(NULL, 'x'), date('2024-01-01', 1), date('2024-01-01', '+1 day', NULL), date('2024-01-01', x'2b3120646179')",
		"SELECT date(b), datetime(a, 'unixepoch') FROM t WHERE date(a) > '2000' ORDER BY date(a, 'unixepoch')", "SELECT date('2024-01-01', '+1 day'), a FROM t", "SELECT strftime('%Y', a), count(*) FROM t GROUP BY strftime('%Y', a)", "UPDATE t SET b = datetime(a, 'unixepoch'), d = julianday(a)",
	})
}

// TestDateRandom compares random time values with random modifiers.
func TestDateRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *dateFrom; seed < *dateFrom+*dateSeeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewSource(int64(seed)))
			pick := func(list []string) string { return list[rnd.Intn(len(list))] }
			value := func() string {
				switch rnd.Intn(4) {
				case 0:
					return pick(timeValues)
				case 1:
					return fmt.Sprintf("%.*f", rnd.Intn(9), rnd.Float64()*5373484)
				case 2:
					return fmt.Sprintf("%.*f", rnd.Intn(5), (rnd.Float64()-0.3)*3e10)
				}
				return fmt.Sprintf("'%04d-%02d-%02d %02d:%02d:%02d.%03d'", rnd.Intn(10000), 1+rnd.Intn(12), 1+rnd.Intn(31), rnd.Intn(24), rnd.Intn(60), rnd.Intn(60), rnd.Intn(1000))
			}
			modifier := func() string {
				switch rnd.Intn(5) {
				case 0, 1:
					return pick(timeModifiers)
				case 2:
					return fmt.Sprintf("%+.*f %s", rnd.Intn(5), (rnd.Float64()-0.5)*float64(int(10)<<rnd.Intn(12)), pick([]string{"seconds", "minutes", "hours", "days", "months", "years"}))
				case 3:
					return fmt.Sprintf("%s%02d:%02d:%02d.%03d", pick([]string{"+", "-"}), rnd.Intn(24), rnd.Intn(60), rnd.Intn(60), rnd.Intn(1000))
				}
				return fmt.Sprintf("%s%04d-%02d-%02d %02d:%02d", pick([]string{"+", "-"}), rnd.Intn(300), rnd.Intn(12), rnd.Intn(31), rnd.Intn(24), rnd.Intn(60))
			}
			var stmts []string
			for range 1500 {
				args := value()
				for range rnd.Intn(4) {
					args += ", '" + modifier() + "'"
				}
				stmts = append(stmts, "SELECT "+allTimes(args)+fmt.Sprintf(", timediff(%s, %s)", value(), value()))
			}
			comparePlans(t, scalarSetup, stmts)
		})
	}
}

// TestDateZones compares "localtime" and "utc" in time zones, each in a
// process of its own.
func TestDateZones(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	if os.Getenv("DATE_ZONE") == "" {
		for _, zone := range []string{"Asia/Tokyo", "America/New_York", "Europe/London", "Australia/Lord_Howe", "Asia/Kolkata", "UTC", ":Asia/Tokyo", "", "JST-9"} {
			t.Run(fmt.Sprintf("%q", strings.ReplaceAll(zone, "/", " ")), func(t *testing.T) {
				t.Parallel()
				cmd := exec.Command(os.Args[0], "-test.run=^TestDateZones$", "-test.count=1", "-test.v")
				cmd.Env = append(os.Environ(), "DATE_ZONE=1", "TZ="+zone)
				out, err := cmd.CombinedOutput()
				if err != nil || !strings.Contains(string(out), "--- PASS: TestDateZones") {
					t.Fatalf("%v\n%s", err, out)
				}
			})
		}
		return
	}
	if os.Getenv("TZ") == "JST-9" {
		db := sqlitecli.NewDB(t, dateSetup())
		for _, m := range []string{"localtime", "utc"} {
			expectRefused(t, db, "SELECT datetime(0, '"+m+"')", "time zone")
		}
		return
	}
	stmts := []string{"SELECT d, " + allTimes("d + 0.123, 'localtime'") + " FROM days WHERE d > 2415000", "SELECT d, " + allTimes("d + 0.123, 'utc'") + " FROM days"}
	for _, m := range []string{"'localtime'", "'utc'", "'localtime', 'utc'", "'utc', 'localtime'", "'localtime', 'localtime'", "'utc', 'utc'", "'LocalTime', '+1 month'", "'+1 month', 'utc', 'start of day'", "'unixepoch', 'localtime', 'subsec'", "'auto', 'localtime'", "'12000 years', 'start of day', 'localtime'"} {
		stmts = append(stmts, "SELECT quote(v), "+allTimes("v, "+m)+" FROM tv")
	}
	// The hours around the changes of 2024.
	for _, day := range []string{"2024-03-10", "2024-11-03", "2024-03-31", "2024-10-27", "2024-04-06 12:00", "2024-10-05 12:00"} {
		for _, m := range []string{"localtime", "utc"} {
			stmts = append(stmts, fmt.Sprintf("WITH RECURSIVE h(x) AS (SELECT 0 UNION ALL SELECT x + 15 FROM h WHERE x < 1440) SELECT x, datetime('%s', x || ' minutes', '%s') FROM h", day, m))
		}
	}
	comparePlans(t, dateSetup(), stmts)
}

// TestDateNow checks what depends on the clock, and compares the plans.
func TestDateNow(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	comparePlans(t, scalarSetup, []string{
		"SELECT current_date = date(), current_time = time('now'), current_timestamp = datetime('NOW'), julianday() = julianday('now'), unixepoch('subsec') = unixepoch('now', 'subsecond'), length(datetime('subsec')), typeof(unixepoch('subsecond')), datetime('now', 'utc') = datetime(), strftime('%s') IS NULL, strftime('%s', 'now') = unixepoch() || ''",
		"SELECT abs(unixepoch() - strftime('%s', 'now')) < 2, a FROM t WHERE current_date > '2020'", "SELECT a FROM t WHERE b < current_timestamp AND a > 1", "SELECT a FROM t WHERE datetime('now') > b", "SELECT current_date IS NULL, count(*) FROM t GROUP BY current_date", "SELECT a FROM t ORDER BY current_time, a", "SELECT count(DISTINCT julianday('now')) FROM t",
		"INSERT INTO u(y) VALUES (current_timestamp IS NULL), (date('now') IS NULL)", "UPDATE t SET b = current_date IS NULL WHERE a < date()", "DELETE FROM t WHERE julianday('now') < a",
	})
	db := sqlitecli.NewDB(t, "CREATE TABLE d(a, b DEFAULT CURRENT_TIMESTAMP, c DEFAULT CURRENT_DATE, d DEFAULT CURRENT_TIME);")
	if err := goExec(db, "INSERT INTO d(a) VALUES (1), (2)"); err != nil {
		t.Fatal(err)
	}
	// The time stays for one row, which an aggregate of many rows is too.
	many := "WITH RECURSIVE c(x) AS (SELECT 0 UNION ALL SELECT x + 1 FROM c WHERE x < 30000) SELECT "
	if got := goLinesIn(db, many+"count(DISTINCT unixepoch('subsec', (x * 0) || ' days')) FROM c"); strings.TrimSpace(got) != "1" {
		t.Errorf("times in one row: %q", got)
	}
	rows := map[string]bool{}
	for _, l := range strings.Fields(goLinesIn(db, many+"unixepoch('subsec', (x * 0) || ' days') || '' FROM c")) {
		rows[l] = true
	}
	if len(rows) < 2 {
		t.Errorf("times of many rows: %v", rows)
	}
	if got := sqlitecli.Run(t, db, "SELECT count(*), count(DISTINCT b), min(b = c || ' ' || d), min(abs(unixepoch(b) - unixepoch()) < 60) FROM d;"); strings.TrimSpace(got) != "2|1|1|1" {
		t.Errorf("defaults: %q", got)
	}
}

// TestDateIndex compares the date functions in indexes, where they cannot
// depend on the clock or the time zone.
func TestDateIndex(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := `CREATE TABLE e(a, b); CREATE INDEX ei ON e(date(a, b)); INSERT INTO e VALUES ('2024-02-29', '+1 day'), (2460310.5, 'start of month'), (NULL, 'localtime');
		CREATE TABLE p(a, b); CREATE INDEX pi ON p(b) WHERE strftime('%Y', a) > '2000'; INSERT INTO p VALUES ('2024-02-29', 1), ('1999-01-01', 2);
		CREATE TABLE n(a); INSERT INTO n VALUES ('2024-01-01'), ('now');`
	comparePlans(t, setup, []string{
		"SELECT * FROM e WHERE date(a, b) = '2024-03-01'", "SELECT b FROM p WHERE strftime('%Y', a) > '2000'", "INSERT INTO e VALUES ('2024-05-05', '-1 month')", "UPDATE e SET b = '+2 days'", "DELETE FROM p WHERE b = 1", "INSERT INTO p VALUES ('12:00', 3)",
		"CREATE INDEX x ON e(julianday(a), timediff(a, '2000-01-01'))",
	})
	db := sqlitecli.NewDB(t, setup)
	for _, s := range []string{
		"INSERT INTO e VALUES ('now', '+1 day')", "INSERT INTO e VALUES ('2024-01-01', 'localtime')", "INSERT INTO e VALUES ('2024-01-01', 'UTC')", "INSERT INTO e VALUES ('subsec', 'x')", "UPDATE e SET b = 'utc'", "INSERT INTO p VALUES ('NOW', 1)", "CREATE INDEX x ON n(datetime(a))", "CREATE INDEX x ON n(timediff(a, a))", "CREATE INDEX x ON n(date())", "CREATE INDEX x ON n(strftime('%Y'))", "CREATE INDEX x ON n(current_date)", "CREATE INDEX x ON n(a) WHERE a < current_timestamp", "CREATE INDEX x ON n(unixepoch('now'))",
		"SELECT timediff(1)", "SELECT current_date()", "SELECT \"current_date\"(1)",
	} {
		_, want := sqlitecli.RunErr(t, db, cliPrelude+"BEGIN; "+s+"; ROLLBACK;\n")
		if got := errString(goExec(db, s)); got != want || want == "" {
			t.Errorf("%s: err = %q, want %q", s, got, want)
		}
	}
}
