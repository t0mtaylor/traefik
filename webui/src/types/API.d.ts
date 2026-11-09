namespace API {
  // ServedBy identifies the container/node/version that answered a dashboard API request.
  type ServedBy = {
    node: string
    nodeName: string
    tier: string
    container: string
    version: string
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
