package config

// ValidateSettings applies the same complete editable-settings rules at save and startup.
func ValidateSettings(cfg *Config) []FieldError {
	_, errs := ParseSettings(cfg.SettingValues())
	if len(errs) > 0 {
		return errs
	}
	if cfg.LLM.Enabled {
		if _, err := cfg.LLM.Resolve(); err != nil {
			errs = append(errs, FieldError{"llm", "enabled LLM configuration is incomplete or invalid"})
		}
	}
	return errs
}

// ValidateListeners includes credentials that are deliberately absent from the public settings API.
func ValidateListeners(cfg *Config) []FieldError {
	var errs []FieldError
	if err := ValidateAPIAccess(cfg.APIAddress, cfg.APIToken, cfg.APIOrigins); err != nil {
		errs = append(errs, FieldError{"api_address", err.Error()})
	}
	if err := validateAPITLS(cfg.APIAddress, cfg.APITLSCert, cfg.APITLSKey); err != nil {
		errs = append(errs, FieldError{"api_address", err.Error()})
	}
	if err := ValidateProxyAccess(cfg.ProxyAddress, cfg.ProxyToken); err != nil {
		errs = append(errs, FieldError{"proxy_address", err.Error()})
	}
	return errs
}
