import { useMemo } from 'react'
import qrcode from 'qrcode-generator'

// The QR code of the pair link, drawn from the module matrix as one SVG path: no library markup or
// data URL ever enters the DOM, and the link itself is never text or an attribute value. The label is
// fixed text for the same reason.
const QUIET = 4 // modules of light margin on every side, as the QR spec asks for

export function PairingQr({ text }: { text: string }) {
  const { size, d } = useMemo(() => {
    const q = qrcode(0, 'M')
    q.addData(text)
    q.make()
    const n = q.getModuleCount()
    let path = ''
    for (let r = 0; r < n; r++) {
      // one run of horizontally adjacent dark modules is one subpath
      for (let c = 0; c < n; c++) {
        if (!q.isDark(r, c)) continue
        let run = 1
        while (c + run < n && q.isDark(r, c + run)) run++
        path += `M${c + QUIET} ${r + QUIET}h${run}v1h-${run}z`
        c += run - 1
      }
    }
    return { size: n + 2 * QUIET, d: path }
  }, [text])
  return (
    <svg
      className="qr"
      role="img"
      aria-label="Pairing QR code"
      viewBox={`0 0 ${size} ${size}`}
      shapeRendering="crispEdges"
    >
      <rect className="qr-light" width={size} height={size} />
      <path className="qr-dark" d={d} />
    </svg>
  )
}
