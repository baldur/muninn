package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/baldur/muninn/internal/ingest"
)

// cmdRaw shows where each export's raw files live, so raw/ can move to an
// external drive (listed in raw_roots) and muninn still knows what it has.
func cmdRaw(args []string, out io.Writer) error {
	fs, vp := newFlags("raw")
	verify := fs.Bool("verify", false, "check folder exports against their manifest (file count and sizes)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	rows, err := e.l.DB.Query(`SELECT id, provider, pulled_at, size, status, raw_path FROM exports ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprint(tw, "EXPORT\tSOURCE\tPULLED\tSIZE\tSTATUS\tWHERE")
	if *verify {
		fmt.Fprint(tw, "\tCHECK")
	}
	fmt.Fprintln(tw)
	where := map[string]int64{}
	missing := 0
	for rows.Next() {
		var id, size int64
		var provider, pulled, status, rel string
		if err := rows.Scan(&id, &provider, &pulled, &size, &status, &rel); err != nil {
			return err
		}
		p, found := e.v.RawFile(rel)
		loc := "vault"
		switch {
		case !found:
			loc, missing = "missing (drive not mounted?)", missing+1
		case !strings.HasPrefix(p, e.v.Root+string(filepath.Separator)):
			loc = "external: " + strings.TrimSuffix(p, string(filepath.Separator)+strings.TrimPrefix(rel, "raw"+string(filepath.Separator)))
		}
		where[loc] += size
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s", id, provider, pulled, ingest.HumanSize(size), status, loc)
		if *verify {
			fmt.Fprintf(tw, "\t%s", verifyExport(p, found))
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
	fmt.Fprintln(out)
	for loc, size := range where {
		fmt.Fprintf(out, "%s: %s\n", loc, ingest.HumanSize(size))
	}
	if missing > 0 {
		fmt.Fprintf(out, "\n%d exports not found: mount the drive or add its folder to raw_roots in config.toml\n", missing)
	}
	return rows.Err()
}

// verifyExport checks a folder export against the manifest written at
// ingest: every listed file present with its size. Single files return "-".
func verifyExport(p string, found bool) string {
	if !found {
		return "-"
	}
	f, err := os.Open(p + ".manifest.tsv")
	if err != nil {
		return "-"
	}
	defer f.Close()
	var n, bad int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		rel, sz, ok := strings.Cut(sc.Text(), "\t")
		if !ok {
			continue
		}
		n++
		want, _ := strconv.ParseInt(sz, 10, 64)
		st, err := os.Stat(filepath.Join(p, filepath.FromSlash(rel)))
		if err != nil || st.Size() != want {
			bad++
		}
	}
	if bad > 0 {
		return fmt.Sprintf("%d of %d files missing or changed", bad, n)
	}
	return fmt.Sprintf("ok (%d files)", n)
}
