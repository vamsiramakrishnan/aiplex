import { lazy } from 'react'
import type { ComponentType } from 'react'
import type { ModuleDescriptor } from './api/client'
import { moduleMeta, type ModuleMeta } from './moduleMeta'

const InspectionPlex = lazy(() => import('./pages/InspectionPlex'))
const MCPlex = lazy(() => import('./pages/MCPlex'))
const A2APlex = lazy(() => import('./pages/A2APlex'))
const LLMPlex = lazy(() => import('./pages/LLMPlex'))
const SkillsPlex = lazy(() => import('./pages/SkillsPlex'))
const ClientPlex = lazy(() => import('./pages/ClientPlex'))
const QuotaOverview = lazy(() => import('./pages/QuotaTabs').then((m) => ({ default: m.QuotaOverview })))

export interface ConsoleModule extends ModuleMeta {
  component: ComponentType
}

const components: Record<string, ComponentType> = {
  inspectionplex: InspectionPlex, mcplex: MCPlex, a2aplex: A2APlex, llmplex: LLMPlex, skillsplex: SkillsPlex, clientplex: ClientPlex, quotaplex: QuotaOverview,
}

// Only components shipped with this console can execute. Discovery advertises
// availability; it never supplies JavaScript URLs or arbitrary navigation.
export const consoleModules: readonly ConsoleModule[] = moduleMeta.map((meta) => ({ ...meta, component: components[meta.name] }))

export function enabledConsoleModules(descriptors: readonly ModuleDescriptor[]): ConsoleModule[] {
  return consoleModules.filter((module) => descriptors.some((d) =>
    d.contract_version === 'v1' && d.name === module.name &&
    d.navigation?.some((entry) => entry.path === module.path),
  ))
}
