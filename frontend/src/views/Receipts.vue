<template>
  <div v-if="session.current">
    <div class="d-flex align-center flex-wrap ga-2 mb-4">
      <h1 class="text-h5 mr-4">{{ session.current.name }}</h1>
      <v-chip-group v-model="filter" mandatory selected-class="text-purple-darken-2">
        <v-chip value="all">All {{ counts.all }}</v-chip>
        <v-chip value="review">Needs review {{ counts.review }}</v-chip>
        <v-chip value="unused">Unused {{ counts.unused }}</v-chip>
        <v-chip value="used">Used {{ counts.used }}</v-chip>
        <v-chip value="deleted">Deleted</v-chip>
      </v-chip-group>
      <v-spacer />
      <div class="text-body-2">
        Unused & eligible: <strong>{{ dollars(eligibleTotal) }}</strong>
      </div>
    </div>

    <v-alert v-if="error" type="error" variant="tonal" class="mb-4">{{ error }}</v-alert>

    <v-data-table
      :headers="headers"
      :items="shown"
      :loading="loading"
      item-value="id"
      density="comfortable"
      hover
      no-data-text="No receipts here yet"
      @click:row="(_, { item }) => open(item.id)"
    >
      <template #item.vendor="{ item }">
        <div class="d-flex align-center ga-2">
          <v-icon v-if="item.needs_review" color="amber-darken-2" size="small" :title="reviewLabel(item)">mdi-alert-circle</v-icon>
          <v-icon v-else-if="item.locked" color="green" size="small" title="Checked by a person">mdi-check-decagram</v-icon>
          <span>{{ item.vendor || "Unknown" }}</span>
        </div>
      </template>
      <template #item.total_amount="{ item }">{{ dollars(item.total_amount) }}</template>
      <template #item.hsa_status="{ item }">
        <v-chip :color="statusColor(item.hsa_status)" size="small" label>{{ item.hsa_status }}</v-chip>
      </template>
      <template #item.used="{ item }">
        <v-chip v-if="item.used" size="small" color="blue-grey" label>Used</v-chip>
      </template>
    </v-data-table>

    <ReceiptDialog v-if="openId" :id="openId" @close="openId = null" @changed="load" />
  </div>
</template>

<script setup>
import { computed, ref, watch } from "vue";
import { api } from "../services/api";
import { session } from "../stores/session";
import ReceiptDialog from "../components/ReceiptDialog.vue";
import { dollars, reviewLabel, statusColor } from "../format";

const receipts = ref([]);
const deleted = ref([]);
const loading = ref(false);
const error = ref("");
const filter = ref("all");
const openId = ref(null);

const headers = [
  { title: "Vendor", key: "vendor" },
  { title: "Date", key: "date" },
  { title: "Amount", key: "total_amount", align: "end" },
  { title: "HSA", key: "hsa_status" },
  { title: "", key: "used", sortable: false },
];

const counts = computed(() => ({
  all: receipts.value.length,
  review: receipts.value.filter((r) => r.needs_review).length,
  unused: receipts.value.filter((r) => !r.used).length,
  used: receipts.value.filter((r) => r.used).length,
}));

const eligibleTotal = computed(() =>
  receipts.value.filter((r) => !r.used && r.hsa_qualified).reduce((s, r) => s + r.total_amount, 0),
);

const shown = computed(() => {
  switch (filter.value) {
    case "review":
      return receipts.value.filter((r) => r.needs_review);
    case "unused":
      return receipts.value.filter((r) => !r.used);
    case "used":
      return receipts.value.filter((r) => r.used);
    case "deleted":
      return deleted.value;
    default:
      return receipts.value;
  }
});

async function load() {
  const aid = session.current?.id;
  if (!aid) return;
  loading.value = true;
  error.value = "";
  try {
    receipts.value = await api.receipts(aid);
    deleted.value = filter.value === "deleted" ? await api.deletedReceipts(aid) : deleted.value;
  } catch (e) {
    error.value = e.message;
  } finally {
    loading.value = false;
  }
}

function open(id) {
  openId.value = id;
}

watch(() => session.current?.id, load, { immediate: true });
watch(filter, (f) => f === "deleted" && load());
</script>
