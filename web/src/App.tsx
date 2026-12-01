import { BrowserRouter, Navigate, Route, Routes } from "react-router-dom"
import type { ReactNode } from "react"
import { AuthProvider, useAuth } from "@/lib/auth"
import { AppLayout } from "@/components/app-layout"
import { LoginPage } from "@/pages/login"
import { SetupPage } from "@/pages/setup"
import { OverviewPage } from "@/pages/overview"
import { MonitorsPage } from "@/pages/monitors"
import { MonitorPage } from "@/pages/monitor"
import { NodePage } from "@/pages/node"
import { SettingsPage } from "@/pages/settings"
import { AuditPage } from "@/pages/audit"

function RequireAuth({ children }: { children: ReactNode }) {
  const { username, setupRequired, loading } = useAuth()
  if (loading) {
    return (
      <div className="flex min-h-svh items-center justify-center text-sm text-muted-foreground">
        Loading…
      </div>
    )
  }
  if (setupRequired) return <Navigate to="/setup" replace />
  if (!username) return <Navigate to="/login" replace />
  return <>{children}</>
}

export function App() {
  return (
    <BrowserRouter>
      <AuthProvider>
        <Routes>
          <Route path="/login" element={<LoginPage />} />
          <Route path="/setup" element={<SetupPage />} />
          <Route
            element={
              <RequireAuth>
                <AppLayout />
              </RequireAuth>
            }
          >
            <Route path="/" element={<OverviewPage />} />
            <Route path="/nodes/:id" element={<NodePage />} />
            <Route path="/monitors" element={<MonitorsPage />} />
            <Route path="/monitors/:id" element={<MonitorPage />} />
            <Route path="/audit" element={<AuditPage />} />
            <Route path="/settings" element={<SettingsPage />} />
          </Route>
          <Route path="*" element={<Navigate to="/" replace />} />
        </Routes>
      </AuthProvider>
    </BrowserRouter>
  )
}

export default App
