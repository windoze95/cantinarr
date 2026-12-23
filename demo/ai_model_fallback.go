package main

var aiModelFallbacks = map[string]struct{ source, description, replacement string }{
	"codex":      {"OpenAI model catalog", "OpenAI chooses the linked account's recommended upgrade or default.", "default"},
	"gemini":     {"Google latest alias", "Google chooses the latest model in the selected Flash, Flash-Lite, or Pro family.", "gemini-flash-latest"},
	"grok":       {"xAI latest alias", "xAI chooses the model behind its rolling grok-build-latest alias.", "grok-build-latest"},
	"grok_oauth": {"xAI remote default", "xAI chooses the linked Grok Build account's remote default.", "grok-4.6"},
}

func aiConfigJSON(provider, model string, fallback bool) map[string]any {
	return map[string]any{"provider": provider, "model": model, "model_fallback_enabled": fallback}
}

func (res aiResolution) fallbackEvent() map[string]any {
	recommendation, ok := aiModelFallbacks[res.Provider]
	if !ok || !res.ModelFallback || res.Model != "demo-retired" {
		return nil
	}
	settings := "/settings/ai"
	if res.Source == "shared" {
		settings = "/settings/credentials"
	}
	return map[string]any{
		"status": "attempting", "succeeded": false, "source": res.Source, "scope": "chat",
		"provider": res.Provider, "selected_model": res.Model, "replacement_model": recommendation.replacement,
		"reason": "The selected demo model is retired.", "recommendation_source": recommendation.source,
		"differences": "This is a simulated fallback. The saved model has not changed.", "settings_path": settings,
	}
}
