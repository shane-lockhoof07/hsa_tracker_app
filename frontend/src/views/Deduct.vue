<template>
  <div v-if="session.current">
    <h1 class="text-h5 mb-2">Reimburse yourself</h1>
    <p class="text-body-2 mb-4">
      Enter how much you want to take out of the HSA. The app picks unused, eligible receipts that add up as close as
      possible without going over (oldest first), and you mark them used.
    </p>
    <v-alert v-if="!session.canWrite" type="info" variant="tonal">You can view this account but not claim from it.</v-alert>
    <template v-else>
      <v-form class="d-flex ga-3 align-start mb-4" @submit.prevent="find">
        <v-text-field v-model.number="amount" label="Amount" type="number" step="0.01" min="0" prefix="$" density="compact" style="max-width: 220px" />
        <v-btn type="submit" color="purple-darken-2" :loading="busy" :disabled="!(amount > 0)">Find receipts</v-btn>
      </v-form>
      <v-alert v-if="error" type="error" variant="tonal" class="mb-4">{{ error }}</v-alert>

      <template v-if="chosen">
        <v-alert v-if="!chosen.length" type="info" variant="tonal">No unused eligible receipts fit that amount.</v-alert>
        <v-card v-else>
          <v-card-title>{{ chosen.length }} receipts · {{ dollars(total) }} of {{ dollars(amount) }}</v-card-title>
          <v-table density="compact">
            <tbody>
              <tr v-for="r in chosen" :key="r.id">
                <td>{{ r.date }}</td>
                <td>{{ r.vendor }}</td>
                <td class="text-end">{{ dollars(r.total_amount) }}</td>
              </tr>
            </tbody>
          </v-table>
          <v-card-text>
            <v-text-field v-model="reason" label="Claim note (e.g. the transfer date)" density="compact" />
            <v-btn color="purple-darken-2" :loading="busy" @click="markUsed">Mark these used</v-btn>
          </v-card-text>
        </v-card>
      </template>
      <v-alert v-if="done" type="success" variant="tonal" class="mt-4">{{ done }}</v-alert>
    </template>
  </div>
</template>

<script setup>
import { computed, ref, watch } from "vue";
import { api } from "../services/api";
import { session } from "../stores/session";
import { dollars } from "../format";

const amount = ref(null);
const chosen = ref(null);
const reason = ref("");
const busy = ref(false);
const error = ref("");
const done = ref("");

const total = computed(() => (chosen.value || []).reduce((s, r) => s + r.total_amount, 0));

async function find() {
  busy.value = true;
  error.value = done.value = "";
  try {
    chosen.value = await api.deduct(session.current.id, Number(amount.value));
  } catch (e) {
    error.value = e.message;
  } finally {
    busy.value = false;
  }
}

async function markUsed() {
  busy.value = true;
  error.value = "";
  let ok = 0;
  try {
    for (const r of chosen.value) {
      await api.updateReceipt(r.id, { used: true, use_reason: reason.value });
      ok++;
    }
    done.value = `Marked ${ok} receipts used (${dollars(total.value)}).`;
    chosen.value = null;
  } catch (e) {
    error.value = `Marked ${ok} of ${chosen.value.length}, then: ${e.message}`;
  } finally {
    busy.value = false;
  }
}

watch(() => session.current?.id, () => {
  chosen.value = null;
  done.value = "";
});
</script>
