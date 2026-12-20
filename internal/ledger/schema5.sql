-- Schema version 5: placeholder dates are "undated". Software writes the
-- Unix epoch (1970-01-01), QuickTime's (1904-01-01), Windows' (1601-01-01)
-- or FAT's (1980-01-01) when it has no date; ingest now drops them, and
-- this clears those already stored (within a day either side, for time zones).
UPDATE items SET ts = '', year = NULL, month = NULL
 WHERE substr(ts, 1, 10) IN ('1969-12-31', '1970-01-01', '1970-01-02',
                             '1903-12-31', '1904-01-01', '1904-01-02',
                             '1600-12-31', '1601-01-01', '1601-01-02',
                             '1979-12-31', '1980-01-01', '1980-01-02');
UPDATE items SET ts_end = ''
 WHERE substr(ts_end, 1, 10) IN ('1969-12-31', '1970-01-01', '1970-01-02', '1904-01-01', '1601-01-01', '1980-01-01');
