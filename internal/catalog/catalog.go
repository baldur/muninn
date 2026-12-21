// Package catalog lists the providers muninn knows how to ask for data,
// with where to request an export and how often to pull it again.
// Links move; when one breaks, search "<provider> download your data".
package catalog

type Provider struct {
	ID            string
	Name          string
	Kind          string // what it mostly holds
	RequestURL    string
	CadenceMonths int    // default months between pulls
	Adapter       string // adapter that reads it ("" = stored until one exists)
}

var Providers = []Provider{
	{"google", "Google Takeout (Gmail, Photos, Maps, YouTube, Chrome...)", "email, photos, location", "https://takeout.google.com", 6, "google-takeout"},
	{"gmail", "Gmail (mbox from Takeout)", "email", "https://takeout.google.com", 6, "gmail-mbox"},
	{"apple", "Apple (iCloud, App Store, Health via device)", "photos, purchases, health", "https://privacy.apple.com", 12, ""},
	{"facebook", "Facebook", "posts, messages, photos", "https://accountscenter.facebook.com/info_and_permissions/dyi", 12, ""},
	{"instagram", "Instagram", "posts, messages, photos", "https://accountscenter.instagram.com/info_and_permissions/dyi", 12, ""},
	{"whatsapp", "WhatsApp (chat export per conversation, in the app)", "messages", "", 12, ""},
	{"strava", "Strava", "activities", "https://www.strava.com/athlete/delete_your_account", 3, "strava"},
	{"garmin", "Garmin Connect", "activities, health", "https://www.garmin.com/account/datamanagement/", 6, ""},
	{"spotify", "Spotify (ask for extended streaming history)", "listening", "https://www.spotify.com/account/privacy/", 12, ""},
	{"amazon", "Amazon", "orders", "https://www.amazon.com/hz/privacy-central/data-requests/preview.html", 12, ""},
	{"linkedin", "LinkedIn", "career, messages", "https://www.linkedin.com/mypreferences/d/download-my-data", 12, ""},
	{"x", "X / Twitter", "posts", "https://x.com/settings/download_your_data", 12, ""},
	{"netflix", "Netflix", "viewing", "https://www.netflix.com/account/getmyinfo", 12, ""},
	{"evernote", "Evernote (export notebooks as ENEX, or evernote-backup for all)", "notes", "https://github.com/vzhd1701/evernote-backup", 12, "evernote"},
	{"microsoft", "Microsoft (Outlook, Skype, OneDrive)", "email, messages", "https://account.microsoft.com/privacy", 12, ""},
	{"uber", "Uber", "trips", "https://myprivacy.uber.com", 12, ""},
	{"airbnb", "Airbnb", "travel", "https://www.airbnb.com/account-settings/privacy-and-sharing", 12, ""},
	{"snapchat", "Snapchat", "messages, memories", "https://accounts.snapchat.com", 12, ""},
	{"reddit", "Reddit", "posts", "https://www.reddit.com/settings/data-request", 12, ""},
	{"github", "GitHub", "code, issues", "https://github.com/settings/admin", 12, ""},
	{"dropbox", "Dropbox", "files", "https://www.dropbox.com", 12, ""},
	{"chrome", "Chrome history (from Google Takeout)", "web visits", "", 0, "google-takeout"},
	{"youtube", "YouTube watch and search history (from Google Takeout)", "videos", "", 0, "google-takeout"},
	{"google-activity", "Google My Activity (from Google Takeout)", "searches, activity", "", 0, "google-takeout"},
	{"google-location", "Google Location History (from Google Takeout)", "places, trips", "", 0, "google-takeout"},
	{"google-calendar", "Google Calendar (from Google Takeout)", "events", "", 0, "google-takeout"},
	{"google-photos", "Google Photos metadata (from Google Takeout)", "photos", "", 0, "google-takeout"},
	{"pilot", "my_google_life pilot summaries", "summaries", "", 0, "pilot-summaries"},
	{"fin", "fin (local finance tool)", "transactions", "", 1, ""},
	{"documents", "Loose documents (PDFs, scans, letters, images)", "documents", "", 0, "documents"},
	{"unknown", "Not recognised yet", "", "", 0, ""},
}

func Get(id string) (Provider, bool) {
	for _, p := range Providers {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}
