package cli

import (
	"fmt"
	"io"
	"math"
	"strings"
	"time"
)

// Heat glyphs from empty to dense. Scale is logarithmic so a year with 20
// emails still shows next to one with 20,000.
var heat = []rune{'·', '░', '▒', '▓', '█'}

func glyph(n, max int) rune {
	if n <= 0 || max <= 0 {
		return heat[0]
	}
	if max == 1 {
		return heat[len(heat)-1]
	}
	f := math.Log1p(float64(n)) / math.Log1p(float64(max))
	i := 1 + int(f*float64(len(heat)-2)+0.5)
	if i >= len(heat) {
		i = len(heat) - 1
	}
	return heat[i]
}

func cmdCoverage(args []string, out io.Writer) error {
	fs, vp := newFlags("coverage")
	by := fs.String("by", "source", "rows: source or kind")
	source := fs.String("source", "", "one source by month")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	if *source != "" {
		return coverageMonths(e, out, *source)
	}
	col := "provider"
	if *by == "kind" {
		col = "kind"
	} else if *by != "source" {
		return fmt.Errorf("--by: source or kind")
	}

	rows, err := e.l.DB.Query(fmt.Sprintf(`SELECT %s, coalesce(year, 0), count(*) FROM items GROUP BY 1, 2`, col))
	if err != nil {
		return err
	}
	defer rows.Close()
	counts := map[string]map[int]int{}
	undated := map[string]int{}
	var names []string
	minY, maxY, maxN := 9999, 0, 0
	for rows.Next() {
		var name string
		var y, n int
		if err := rows.Scan(&name, &y, &n); err != nil {
			return err
		}
		if counts[name] == nil {
			counts[name] = map[int]int{}
			names = append(names, name)
		}
		if y == 0 {
			undated[name] += n
			continue
		}
		counts[name][y] = n
		minY, maxY = min(minY, y), max(maxY, y)
		maxN = max(maxN, n)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(names) == 0 {
		fmt.Fprintln(out, "no items yet: drop exports in the inbox and run `muninn ingest`")
		return nil
	}
	if maxY == 0 { // everything undated
		minY, maxY = time.Now().Year(), time.Now().Year()
	}
	// Ignore absurd dates (epoch-zero mail, clock errors) in the axis.
	if cur := time.Now().Year(); maxY > cur+1 {
		maxY = cur + 1
	}
	if minY < 1970 {
		minY = 1970
	}

	w := 0
	for _, n := range names {
		w = max(w, len(n))
	}
	// Axis: a label at each decade (or the first year), one column per year.
	axis := []rune(strings.Repeat(" ", maxY-minY+1+6))
	for y := minY; y <= maxY; y++ {
		if y%10 == 0 || y == minY {
			lbl := fmt.Sprint(y)
			for i, c := range lbl {
				if p := y - minY + i; p < len(axis) {
					axis[p] = c
				}
			}
		}
	}
	fmt.Fprintf(out, "%-*s  %s\n", w, "", strings.TrimRight(string(axis), " "))
	for _, n := range names {
		var b strings.Builder
		total := undated[n]
		for y := minY; y <= maxY; y++ {
			c := counts[n][y]
			total += c
			b.WriteRune(glyph(c, maxN))
		}
		for y, c := range counts[n] {
			if y < minY || y > maxY {
				total += c
			}
		}
		line := fmt.Sprintf("%-*s  %s  %s", w, n, b.String(), num(total))
		if undated[n] > 0 {
			line += fmt.Sprintf(" (%s undated)", num(undated[n]))
		}
		fmt.Fprintln(out, line)
	}
	fmt.Fprintf(out, "\n%s = none  %s → %s = fewer → more (log scale, densest year %s)\n",
		string(heat[0]), string(heat[1]), string(heat[len(heat)-1]), num(maxN))
	return nil
}

func coverageMonths(e *env, out io.Writer, source string) error {
	rows, err := e.l.DB.Query(`SELECT year, month, count(*) FROM items WHERE provider = ? AND year IS NOT NULL GROUP BY 1, 2`, source)
	if err != nil {
		return err
	}
	defer rows.Close()
	counts := map[int][13]int{}
	maxN := 0
	var years []int
	for rows.Next() {
		var y, m, n int
		if err := rows.Scan(&y, &m, &n); err != nil {
			return err
		}
		row, ok := counts[y]
		if !ok {
			years = append(years, y)
		}
		row[m] = n
		counts[y] = row
		maxN = max(maxN, n)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(years) == 0 {
		fmt.Fprintf(out, "no dated items for %q\n", source)
		return nil
	}
	minY, maxY := years[0], years[0]
	for _, y := range years {
		minY, maxY = min(minY, y), max(maxY, y)
	}
	fmt.Fprintf(out, "%s by month\n      J F M A M J J A S O N D\n", source)
	for y := minY; y <= maxY; y++ {
		row := counts[y]
		var b strings.Builder
		total := 0
		for m := 1; m <= 12; m++ {
			b.WriteRune(glyph(row[m], maxN))
			b.WriteByte(' ')
			total += row[m]
		}
		fmt.Fprintf(out, "%d  %s %s\n", y, b.String(), num(total))
	}
	return nil
}
