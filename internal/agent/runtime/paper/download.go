package paper

import "github.com/sodinq/territory/internal/agent/runtime/papermc"

// DefaultPaperAPI is the PaperMC "Fill" v3 endpoint. v2 was retired: requests
// to api.papermc.io/v2 answer 410 Gone.
const DefaultPaperAPI = papermc.DefaultAPI

// NewDownloader returns the PaperMC downloader against the public API.
func NewDownloader() Downloader {
	return &papermc.Downloader{APIURL: DefaultPaperAPI, Project: "paper"}
}
