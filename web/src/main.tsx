import { createRoot } from 'react-dom/client'
import { App } from './components/App'
import { pairUnlessHeld } from './components/session'
import { takeCodeFromUrl } from './token/token'
import './styles.css'

// Before createRoot: the fragment is read once and stripped, so no component and no render ever sees
// the code in the URL. The promise is made HERE, outside React, so StrictMode's second effect can only
// re-subscribe to the one request instead of sending another. No code, no promise: nothing to settle.
// A window that already holds a working login drops the code instead of minting another device.
const code = takeCodeFromUrl()
const pairing = code ? pairUnlessHeld(code) : null

const root = document.getElementById('root')
if (!root) throw new Error('index.html has no #root')
createRoot(root).render(<App pairing={pairing} />)
