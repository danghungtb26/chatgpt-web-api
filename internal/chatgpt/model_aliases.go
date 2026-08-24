package chatgpt

var webModelAliases = map[string]string{
	// The public GPT-5.6 alias is the Sol family. ChatGPT Web also exposes a
	// generic gpt-5-6 router, but that route may select the low-latency model and
	// has materially different file-recall behavior. Keep the public alias tied
	// to the account catalog's explicit Sol route.
	"gpt-5.6":          "gpt-5.6-sol-wm",
	"gpt-5.6-pro":      "gpt-5-6-pro",
	"gpt-5.6-thinking": "gpt-5-6-thinking",
	"gpt-5.5-pro":      "gpt-5-5-pro",
	"gpt-5.5-thinking": "gpt-5-5-thinking",
	"gpt-5.5":          "gpt-5-5",
	"gpt-5.3-instant":  "gpt-5-3-instant",
	"gpt-5.3":          "gpt-5-3",
	"gpt-5.3-mini":     "gpt-5-3-mini",
	"o3":               "o3",
}

var publicModelAliases = func() map[string]string {
	out := make(map[string]string, len(webModelAliases))
	for publicID, webSlug := range webModelAliases {
		if _, exists := out[webSlug]; !exists {
			out[webSlug] = publicID
		}
	}
	return out
}()

func resolveWebModelSlug(model string) string {
	if slug, ok := webModelAliases[model]; ok {
		return slug
	}
	return model
}

func publicModelID(slug string) string {
	if id, ok := publicModelAliases[slug]; ok {
		return id
	}
	return slug
}
