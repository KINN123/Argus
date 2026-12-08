import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { App } from '@/App'
import { ErrorBoundary } from '@/components/ui/error-boundary'
import '@/index.css'

const container = document.getElementById('root')
if (!container) throw new Error('#root 不存在（index.html 被改坏了？）')

createRoot(container).render(
  <StrictMode>
    {/* 最后一道网：外壳本身抛错时也给出提示，而不是白屏 */}
    <ErrorBoundary>
      <App />
    </ErrorBoundary>
  </StrictMode>,
)
