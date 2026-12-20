// Package fixtures holds synthetic test data shared across packages.
// Everything here is invented; real archive data never goes in the repo.
package fixtures

import (
	"archive/zip"
	"os"
	"testing"
)

// WriteZip builds a zip from name→content pairs.
func WriteZip(t testing.TB, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// StravaCSV mimics Strava's activities.csv, including its BOM and the
// repeated "Distance" column.
const StravaCSV = "\ufeffActivity ID,Activity Date,Activity Name,Activity Type,Activity Description,Elapsed Time,Distance,Filename,Distance\n" +
	"1001,\"Jun 15, 2026, 7:01:02 AM\",Morning Run,Run,,1800,5.2,activities/1001.fit.gz,5200.0\n" +
	"1002,\"Aug 3, 2019, 5:30:00 PM\",Evening Ride,Ride,\"Windy, invented\",3600,20.1,activities/1002.gpx,20100.0\n"
