import '@testing-library/jest-dom/vitest'
import { cleanup } from '@testing-library/react'
import { afterEach } from 'vitest'
import { clearToken } from '../token/token'
import { resetSide, resetUsage } from './fetch'

afterEach(() => {
  cleanup()
  resetUsage()
  resetSide()
  clearToken()
  sessionStorage.clear()
  localStorage.clear()
})
