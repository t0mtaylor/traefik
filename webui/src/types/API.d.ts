namespace API {
  // ServedBy identifies the container/node/version that answered a dashboard API request.
  type ServedBy = {
    node: string
    nodeName: string
    tier: string
    container: string
    version: string
  }
  // MiddlewareUsage is one router that applies a middleware (config-derived, instance-wide).
  type MiddlewareUsage = {
    router: string
    protocol: 'http' | 'tcp' | string
    entryPoints?: string[]
    tls: boolean
    rule?: string
    service?: string
    status?: string
  }
  type Version = {
    Codename: string
    Version: string
    disableDashboardAd: boolean
    startDate: string
    dashboardName?: string
    servedBy?: ServedBy
  }
}
