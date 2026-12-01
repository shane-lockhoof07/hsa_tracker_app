import { createRouter, createWebHistory } from "vue-router";
import { session } from "../stores/session";

const routes = [
  { path: "/", redirect: "/receipts" },
  { path: "/login", name: "Login", component: () => import("../views/Login.vue"), meta: { public: true } },
  { path: "/receipts", name: "Receipts", component: () => import("../views/Receipts.vue") },
  { path: "/upload", name: "Upload", component: () => import("../views/Upload.vue") },
  { path: "/deduct", name: "Deduct", component: () => import("../views/Deduct.vue") },
  { path: "/account", name: "Account", component: () => import("../views/Account.vue") },
  { path: "/admin", name: "Admin", component: () => import("../views/Admin.vue"), meta: { admin: true } },
  { path: "/:rest(.*)*", redirect: "/receipts" },
];

const router = createRouter({
  history: createWebHistory(import.meta.env.BASE_URL || "/"),
  routes,
});

router.beforeEach(async (to) => {
  if (!session.loaded) await session.load();
  if (to.meta.public) return session.user && to.name === "Login" ? "/receipts" : true;
  if (!session.user) return { name: "Login", query: { next: to.fullPath } };
  if (to.meta.admin && !session.isAdmin) return "/receipts";
  return true;
});

export default router;
