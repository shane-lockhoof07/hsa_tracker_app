<template>
  <v-row justify="center" class="mt-12">
    <v-col cols="12" sm="8" md="5">
      <v-card>
        <v-card-title class="text-h5 pt-6 px-6">Sign in</v-card-title>
        <v-card-text class="px-6">
          <v-form @submit.prevent="submit">
            <v-text-field v-model="username" label="Username" autocomplete="username" autofocus />
            <v-text-field v-model="password" label="Password" type="password" autocomplete="current-password" />
            <v-alert v-if="error" type="error" variant="tonal" class="mb-4">{{ error }}</v-alert>
            <v-btn type="submit" color="purple-darken-2" block :loading="busy" :disabled="!username || !password">
              Sign in
            </v-btn>
          </v-form>
        </v-card-text>
      </v-card>
      <v-card v-if="demo.enabled" class="mt-4" variant="tonal" color="amber-darken-3">
        <v-card-title class="text-subtitle-1">This is a demo</v-card-title>
        <v-card-text>
          Everything here is made up, the AI answers are canned (no real model is called), and it all resets at
          {{ demo.resets_at_utc }} UTC. Pick someone to be:
          <v-list bg-color="transparent" density="compact" class="mt-2">
            <v-list-item v-for="a in demo.accounts" :key="a.username" :title="a.display_name" :subtitle="a.about">
              <template #append>
                <v-btn size="small" variant="flat" color="purple-darken-2" @click="signInAs(a)">Sign in</v-btn>
              </template>
            </v-list-item>
          </v-list>
        </v-card-text>
      </v-card>
    </v-col>
  </v-row>
</template>

<script setup>
import { onMounted, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { session } from "../stores/session";
import { api } from "../services/api";

const route = useRoute();
const router = useRouter();
const username = ref("");
const password = ref("");
const busy = ref(false);
const error = ref("");
const demo = ref({ enabled: false, accounts: [] });

onMounted(async () => {
  try {
    demo.value = await api.demo();
  } catch {
    /* not a demo */
  }
});

function signInAs(a) {
  username.value = a.username;
  password.value = a.password;
  submit();
}

async function submit() {
  busy.value = true;
  error.value = "";
  try {
    await session.login(username.value, password.value);
    password.value = "";
    const n = route.query.next;
    // Only a path inside this app: never "//host" or a full URL.
    const next = typeof n === "string" && n.startsWith("/") && !n.startsWith("//") ? n : "/receipts";
    router.push(next);
  } catch (e) {
    error.value = e.message;
  } finally {
    busy.value = false;
  }
}
</script>
