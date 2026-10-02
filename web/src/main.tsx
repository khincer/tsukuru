import { createRoot } from 'react-dom/client'
import { App } from './components/App'
import { pair } from './components/session'
import { takeCodeFromUrl } from './token/token'
import './styles.css'

// Before createRoot: the fragment is read once and stripped, so no component and no render ever sees
// the code in the URL. The promise is made HERE, outside React, so StrictMode's second effect can only
// re-subscribe to the one request instead of sending another. No code, no promise: nothing to settle.
const code = takeCodeFromUrl()
const pairing = code ? pair(code) : null

const root = document.getElementById('root')
if (!root) throw new Error('index.html has no #root')
createRoot(root).render(<App pairing={pairing} />)
