import '@testing-library/jest-dom/vitest'
import { cleanup } from '@testing-library/react'
import { afterEach } from 'vitest'
import { clearToken } from '../token/token'
import { resetUsage } from './fetch'

afterEach(() => {
  cleanup()
  resetUsage()
  clearToken()
  sessionStorage.clear()
  localStorage.clear()
})
