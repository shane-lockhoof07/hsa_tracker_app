// HTTP client for the HSA API. Same origin (the frontend's nginx proxies
// <base>/api to the API), session in an HttpOnly cookie the script never
// sees, and the CSRF header on every state-changing request.

const BASE = `${import.meta.env.BASE_URL}api`.replace(/\/+/g, "/");

export class ApiError extends Error {
  constructor(status, message, body) {
    super(message);
    this.status = status;
    this.body = body;
  }
}

let onUnauthorized = () => {};
export function whenSignedOut(fn) {
  onUnauthorized = fn;
}

async function request(method, path, { json, form, query } = {}) {
  const headers = {};
  let body;
  if (method !== "GET") headers["X-Requested-With"] = "hsa";
  if (json !== undefined) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(json);
  } else if (form) {
    body = form;
  }
  let url = BASE + path;
  if (query) url += "?" + new URLSearchParams(query).toString();
  const res = await fetch(url, { method, headers, body, credentials: "same-origin" });
  if (res.status === 204) return null;
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = null;
  }
  if (!res.ok) {
    if (res.status === 401 && path !== "/auth/login") onUnauthorized();
    const msg = (data && (data.message || data.error)) || `Request failed (${res.status})`;
    throw new ApiError(res.status, msg, data);
  }
  return data;
}

const get = (p, query) => request("GET", p, { query });
const post = (p, json) => request("POST", p, { json });
const put = (p, json) => request("PUT", p, { json });
const patch = (p, json) => request("PATCH", p, { json });
const del = (p) => request("DELETE", p);

export const api = {
  demo: () => get("/demo"),

  // session
  login: (username, password) => post("/auth/login", { username, password }),
  logout: () => post("/auth/logout"),
  me: () => get("/auth/me"),
  changePassword: (current_password, new_password) => post("/auth/password", { current_password, new_password }),
  logoutEverywhere: () => post("/auth/logout-everywhere"),
  myUsage: () => get("/me/ai-usage"),

  // accounts and members
  accounts: () => get("/accounts"),
  createAccount: (name) => post("/accounts", { name }),
  renameAccount: (aid, name) => patch(`/accounts/${aid}`, { name }),
  members: (aid) => get(`/accounts/${aid}/members`),
  addMember: (aid, username, role) => post(`/accounts/${aid}/members`, { username, role }),
  setMemberRole: (aid, uid, role) => put(`/accounts/${aid}/members/${uid}`, { role }),
  removeMember: (aid, uid) => del(`/accounts/${aid}/members/${uid}`),
  leaveAccount: (aid) => post(`/accounts/${aid}/leave`),

  // receipts
  receipts: (aid) => get(`/accounts/${aid}/receipts`),
  deletedReceipts: (aid) => get(`/accounts/${aid}/receipts/deleted`),
  upload: (aid, file) => {
    const form = new FormData();
    form.append("file", file);
    return request("POST", `/accounts/${aid}/receipts`, { form });
  },
  deduct: (aid, amount) => post(`/accounts/${aid}/deduct`, { amount }),
  receipt: (id) => get(`/receipts/${id}`),
  updateReceipt: (id, changes) => put(`/receipts/${id}`, changes),
  deleteReceipt: (id) => del(`/receipts/${id}`),
  restoreReceipt: (id) => post(`/receipts/${id}/restore`),
  extractions: (id) => get(`/receipts/${id}/extractions`),
  confirm: (id) => post(`/receipts/${id}/confirm`),
  suggestion: (id, action) => post(`/receipts/${id}/suggestion`, { action }),
  labelItems: (id, items) => put(`/receipts/${id}/items`, { items }),
  previewUrl: (id) => `${BASE}/receipts/${id}/preview`,
  fileUrl: (id) => `${BASE}/receipts/${id}/file`,

  // admin
  users: () => get("/admin/users"),
  createUser: (u) => post("/admin/users", u),
  updateUser: (uid, changes) => patch(`/admin/users/${uid}`, changes),
  resetPassword: (uid, password) => post(`/admin/users/${uid}/password`, { password }),
  audit: (query) => get("/admin/audit", query),
  providers: () => get("/admin/ai/providers"),
  createProvider: (p) => post("/admin/ai/providers", p),
  updateProvider: (pid, p) => patch(`/admin/ai/providers/${pid}`, p),
  deleteProvider: (pid) => del(`/admin/ai/providers/${pid}`),
  testProvider: (pid, model) => post(`/admin/ai/providers/${pid}/test`, { model }),
  routes: () => get("/admin/ai/routes"),
  saveRoute: (route, body) => put(`/admin/ai/routes/${route}`, body),
  limits: () => get("/admin/ai/limits"),
  setDefaultLimit: (usd) => put("/admin/ai/limits/default", { usd }),
  setUserLimit: (uid, usd) => put(`/admin/ai/limits/users/${uid}`, { usd }),
  jobs: () => get("/admin/jobs"),
  setSchedule: (window, timezone) => put("/admin/jobs/schedule", { window, timezone }),
  runNow: () => post("/admin/jobs/run-now"),
  update: () => get("/admin/update"),
  startUpdate: (to) => post("/admin/update", { to }),
};
