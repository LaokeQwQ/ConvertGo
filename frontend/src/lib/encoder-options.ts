const RESERVED_ENCODER_OPTIONS = new Set([
  'i', 'input', 'y', 'n', 'overwrite', 'f', 'format', 'o', 'output',
  'map', 'filter', 'filter_complex', 'filter_script', 'filter_complex_script',
  'vf', 'af', 'ss', 'to', 't',
  'c', 'codec', 'vcodec', 'acodec', 'scodec', 'dcodec',
  'vn', 'an', 'sn', 'dn',
  'progress', 'nostdin', 'stdin',
  'hwaccel', 'hwaccel_device', 'init_hw_device', 'filter_hw_device', 'vaapi_device',
  'vstats', 'vstats_file', 'passlogfile', 'sdp_file', 'dump_attachment', 'attach',
  'pre', 'fpre', 'vpre', 'apre', 'spre',
  'report', 'loglevel', 'v', 'stats', 'stats_period',
  'stats_enc_pre', 'stats_enc_post', 'stats_mux_pre',
  'stats_enc_pre_fmt', 'stats_enc_post_fmt', 'stats_mux_pre_fmt',
  'override_ffserver', 'dump', 'hex',
  'protocol', 'protocols', 'protocol_blacklist', 'protocol_whitelist',
])

export function normalizeEncoderOptionKey(key: string): string {
  return key.trim().replace(/^-+/, '').toLowerCase()
}

export function isReservedEncoderOption(key: string): boolean {
  const normalized = normalizeEncoderOptionKey(key)
  if (!normalized) return true
  const base = normalized.split(':', 1)[0]
  if (!base) return true
  return (
    RESERVED_ENCODER_OPTIONS.has(normalized) ||
    RESERVED_ENCODER_OPTIONS.has(base) ||
    normalized.startsWith('map_') ||
    normalized.startsWith('filter_complex')
  )
}

export function parseEncoderOptions(text: string): Record<string, string> | null {
  const options: Record<string, string> = Object.create(null)
  const seenNormalized = new Set<string>()
  for (const line of text.split(/\r?\n/)) {
    if (!line.trim()) continue
    const separator = line.indexOf('=')
    if (separator <= 0) return null
    const key = line.slice(0, separator).trim()
    const value = line.slice(separator + 1).trim()
    if (!/^[a-zA-Z0-9_:-]+$/.test(key) || !value || key.includes('\0') || value.includes('\0')) return null
    const normalized = normalizeEncoderOptionKey(key)
    if (!normalized || isReservedEncoderOption(key) || seenNormalized.has(normalized)) return null
    seenNormalized.add(normalized)
    options[key] = value
  }
  return options
}
