package paper

import "github.com/sodinq/territory/internal/agent/runtime/papermc"

const DefaultPaperAPI = papermc.DefaultAPI

func NewDownloader() Downloader {
	return &papermc.Downloader{APIURL: DefaultPaperAPI, Project: "paper"}
}
