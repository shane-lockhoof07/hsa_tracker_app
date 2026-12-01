<template>
  <v-app>
    <v-system-bar v-if="session.demo" color="amber-darken-2" class="justify-center">
      Demo: all data is made up and resets nightly. AI answers are canned, at no cost.
    </v-system-bar>
    <template v-if="session.user">
      <v-app-bar color="purple-darken-2" density="comfortable">
        <v-app-bar-nav-icon @click="drawer = !drawer" aria-label="Menu" />
        <v-toolbar-title>HSA Receipts</v-toolbar-title>
        <v-select
          v-if="session.accounts.length"
          :model-value="session.current?.id"
          :items="session.accounts"
          item-title="name"
          item-value="id"
          density="compact"
          variant="solo-filled"
          hide-details
          flat
          class="account-picker"
          aria-label="HSA account"
          @update:model-value="session.select"
        />
      </v-app-bar>

      <v-navigation-drawer v-model="drawer">
        <v-list nav>
          <v-list-item v-for="item in menu" :key="item.to" :to="item.to" :prepend-icon="item.icon" :title="item.title" />
        </v-list>
        <template #append>
          <v-list nav>
            <v-list-item prepend-icon="mdi-account-circle" :title="session.user.display_name" to="/account" />
            <v-list-item prepend-icon="mdi-logout" title="Sign out" @click="signOut" />
          </v-list>
        </template>
      </v-navigation-drawer>
    </template>

    <v-main>
      <v-container fluid class="page">
        <v-alert
          v-if="session.user && !session.accounts.length && $route.name !== 'Account' && $route.name !== 'Admin'"
          type="info"
          variant="tonal"
          class="mb-4"
        >
          You're not part of an HSA account yet. Create one under
          <router-link to="/account">Account</router-link>, or ask its owner to add you.
        </v-alert>
        <router-view />
      </v-container>
    </v-main>
  </v-app>
</template>

<script setup>
import { computed, ref } from "vue";
import { useRouter } from "vue-router";
import { session } from "./stores/session";
import { whenSignedOut } from "./services/api";

const router = useRouter();
const drawer = ref(true);

const menu = computed(() => {
  const items = [
    { title: "Receipts", icon: "mdi-receipt-text-outline", to: "/receipts" },
    { title: "Upload", icon: "mdi-cloud-upload-outline", to: "/upload" },
    { title: "Reimburse", icon: "mdi-calculator", to: "/deduct" },
    { title: "Account", icon: "mdi-account-group-outline", to: "/account" },
  ];
  if (session.isAdmin) items.push({ title: "Administration", icon: "mdi-shield-account-outline", to: "/admin" });
  return items;
});

async function signOut() {
  await session.logout();
  router.push("/login");
}

// A session that ended elsewhere (expired, signed out everywhere).
whenSignedOut(() => {
  session.forget();
  if (router.currentRoute.value.name !== "Login") router.push({ name: "Login" });
});
</script>

<style>
.page {
  max-width: 1200px;
}
.account-picker {
  max-width: 260px;
  margin-right: 12px;
}
</style>
