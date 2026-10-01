import { createRoot } from 'react-dom/client'
import { App } from './components/App'
import { takeTokenFromUrl } from './token/token'
import './styles.css'

// Before createRoot: the fragment is read once, stored and stripped, so no component and no render
// ever sees the token in the URL.
takeTokenFromUrl()

const root = document.getElementById('root')
if (!root) throw new Error('index.html has no #root')
createRoot(root).render(<App />)