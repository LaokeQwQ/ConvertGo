package config

import "strings"

var reservedEncoderOptions = map[string]struct{}{
	"i":                     {},
	"input":                 {},
	"y":                     {},
	"n":                     {},
	"overwrite":             {},
	"f":                     {},
	"format":                {},
	"o":                     {},
	"output":                {},
	"map":                   {},
	"filter":                {},
	"filter_complex":        {},
	"filter_script":         {},
	"filter_complex_script": {},
	"vf":                    {},
	"af":                    {},
	"ss":                    {},
	"to":                    {},
	"t":                     {},
	"c":                     {},
	"codec":                 {},
	"vcodec":                {},
	"acodec":                {},
	"scodec":                {},
	"dcodec":                {},
	"vn":                    {},
	"an":                    {},
	"sn":                    {},
	"dn":                    {},
	"progress":              {},
	"nostdin":               {},
	"stdin":                 {},
	"hwaccel":               {},
	"hwaccel_device":        {},
	"init_hw_device":        {},
	"filter_hw_device":      {},
	"vaapi_device":          {},
	"vstats":                {},
	"vstats_file":           {},
	"passlogfile":           {},
	"sdp_file":              {},
	"dump_attachment":       {},
	"attach":                {},
	"pre":                   {},
	"fpre":                  {},
	"vpre":                  {},
	"apre":                  {},
	"spre":                  {},
	"report":                {},
	"loglevel":              {},
	"v":                     {},
	"stats":                 {},
	"stats_period":          {},
	"stats_enc_pre":         {},
	"stats_enc_post":        {},
	"stats_mux_pre":         {},
	"stats_enc_pre_fmt":     {},
	"stats_enc_post_fmt":    {},
	"stats_mux_pre_fmt":     {},
	"override_ffserver":     {},
	"dump":                  {},
	"hex":                   {},
	"protocol":              {},
	"protocols":             {},
	"protocol_blacklist":    {},
	"protocol_whitelist":    {},
}

func normalizeEncoderOptionKey(key string) string {
	return strings.ToLower(strings.TrimLeft(strings.TrimSpace(key), "-"))
}

// IsReservedEncoderOption reports whether an encoder option key is empty after
// trimming leading dashes or targets a reserved/dangerous FFmpeg flag (such as
// file I/O, stream selection, filtergraphs, codec overrides, or log/progress controls).
func IsReservedEncoderOption(key string) bool {
	trimmed := normalizeEncoderOptionKey(key)
	if trimmed == "" {
		return true
	}
	base := strings.SplitN(trimmed, ":", 2)[0]
	if base == "" {
		return true
	}
	if _, reserved := reservedEncoderOptions[base]; reserved {
		return true
	}
	return strings.HasPrefix(base, "map_") || strings.HasPrefix(base, "filter_complex")
}
