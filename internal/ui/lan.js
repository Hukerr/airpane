function formatHostPort(ip, port) {
  const cleanIP = String(ip || '').trim().replace(/^\[|\]$/g, '');
  const p = Number(port) || 9477;
  if (!cleanIP) return '';
  return cleanIP.includes(':') ? `[${cleanIP}]:${p}` : `${cleanIP}:${p}`;
}

// Validate syntax here. The daemon checks the current interface and subnet on every dial.
function normAddr(raw) {
  const input = String(raw || '').trim().replace(/：/g, ':').replace(/。/g, '.').toLowerCase();
  if (!input || /[^\da-f.:[\]]/.test(input)) return '';
  const match = input.match(/^(?:\[([a-f0-9:]+)\]|(\d+\.\d+\.\d+\.\d+))(?::(\d{1,5}))?$/);
  const port = Number(match?.[3] ?? 9477);
  if (port < 1 || port > 65535) return '';
  if (match?.[2]) {
    const ip = match[2].split('.').map(Number);
    if (ip.some(n => n > 255) || ip.join('.') !== match[2]) return '';
    const [a, b] = ip;
    if (a === 10 || a === 127 || (a === 172 && b >= 16 && b <= 31) ||
        (a === 192 && b === 168) || (a === 169 && b === 254)) return formatHostPort(match[2], port);
    return '';
  }
  const host = match?.[1] || input;
  if (!host.includes(':') || !/^[a-f0-9:]+$/.test(host)) return '';
  try {
    const ip = new URL('http://[' + host + ']').hostname.slice(1, -1);
    if (ip === '::1' || (/^f[cd]/.test(ip) && !ip.startsWith('fd7a:115c:a1e0:'))) return formatHostPort(ip, port);
  } catch (_) {}
  return '';
}
