package apkmirror

// Hints pre-fill the app page for packages we already know, so ordinary runs never search.
// They are only a first guess: the release page must name the package and the downloaded
// file is verified, and a wrong hint falls through to search. Override in settings.json.
var Hints = map[string]string{
	"bbc.iplayer.android":                          "british-broadcasting-corporation/bbc-iplayer-android-tv-2",
	"com.future.moviesByFawesomeAndroidTV":         "future-today-inc/fawesome-movies-tv-shows",
	"com.google.android.youtube.tv":                "google-inc/youtube-for-android-tv-android-tv",
	"com.google.android.youtube.tvunplugged":       "google-inc/youtube-tv-watch-record-live-tv-android-tv",
	"com.bamnetworks.mobile.android.gameday.atbat": "mlb-advanced-media-l-p/mlb-com-at-bat-android-tv",
	"com.xumo.xumo.tv":                             "xumo/xumo-for-android-tv-free-tv-shows-movies-android-tv",
	"de.prosiebensat1digital.seventv":              "sevenone-entertainment-group-gmbh/joyn-deine-streaming-app-android-tv",
	"it.rainet.androidtv":                          "rai-radiotelevisione-italiana-s-p-a/raiplay-per-android-tv-android-tv",
	"com.amazon.amazonvideo.livingroom":            "amazon-mobile-llc/prime-video-android-tv-android-tv",
	"com.netflix.ninja":                            "netflix-inc/netflix-android-tv",
	"com.disney.disneyplus":                        "disney/disney-android-tv",
	"com.cbs.ott":                                  "cbs-interactive-inc/paramount-2",
	"com.espn.score_center":                        "disney/espn-android-tv",
	"com.peacocktv.peacockandroid":                 "peacock-tv-llc/peacock-tv-android-tv",
	"tv.pluto.android":                             "pluto-inc/pluto-tv-android-tv",
	"com.twentyfouri.tvbridge.rte":                 "rte/rte-player-android-tv",
	"com.tubitv":                                   "tubi-tv/tubi-free-movies-live-tv-android-tv",
	"tv.twitch.android.app":                        "twitch-interactive-inc/twitch-android-tv",
	"com.univision.prendetv":                       "univision-communications-inc/vix-cine-y-tv-en-espanol-android-tv",
	"com.wbd.hbomax":                               "warnermedia-direct-llc/hbo-max-stream-movies-tv-android-tv",
	"com.discovery.dplay":                          "discovery-digital/discovery-stream-tv-shows-3",
	"it.mediaset.infinitytv":                       "rti-spa/infinity-android-tv",
	"com.formulaone.production":                    "formula-one-digital-media-limited/f1-tv-android-tv",
}
