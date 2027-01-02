package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import java.nio.ByteBuffer
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class PreviewSettingsOrgBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/preview_settings_org_manifest.json")
    private val preview = manifest.getValue("preview_rtc").jsonObject

    private fun cases(doc: JsonObject, suite: String, count: Int): List<JsonObject> {
        assertEquals(setOf("preview_rtc", "settings_meta", "organization_state"), manifest.keys)
        assertEquals(setOf("signaling", "fsm", "datachannel", "rolling_upgrade", "machine_projection"), preview.keys)
        assertEquals(JsonPrimitive(1), doc.getValue(if (suite == "settings_meta") "schema" else "version"))
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = rows.map { it.getValue("name") }
        assertEquals(count, names.size)
        assertEquals(count, names.distinct().size)
        assertEquals((manifest[suite] ?: preview.getValue(suite)).jsonArray, names)
        return rows
    }

    private fun JsonObject.fields(vararg keys: String) = JsonObject(filterKeys { it in keys })
    private fun JsonObject.flag(key: String) = this[key]?.jsonPrimitive?.boolean == true
    private fun request(operation: String, input: JsonElement) = buildJsonObject {
        put("operation", JsonPrimitive(operation))
        put("input", input)
    }.toString()

    private fun rtc(operation: String, input: JsonElement) =
        Json.parseToJsonElement(NativeBridge.projectPreviewRtc(request(operation, input))).jsonObject

    private fun validation(row: JsonObject, result: JsonObject) {
        assertEquals(row.getValue("valid"), result.getValue("valid"))
        if (row.flag("valid")) {
            assertEquals(row.fields("valid"), result)
        } else {
            assertEquals(setOf("valid", "error"), result.keys)
            assertTrue(result.getValue("error").jsonPrimitive.content.contains(row.getValue("error").jsonPrimitive.content))
        }
    }

    @Test fun signalsRoutesAndMachineProjection() {
        val signals = read("spec/fixtures/preview-rtc/signaling.json")
        for (row in cases(signals, "signaling", 16)) validation(row, rtc("signaling", row.getValue("payload")))
        val rolling = read("spec/fixtures/preview-rtc/rolling-upgrade.json")
        for (row in cases(rolling, "rolling_upgrade", 4)) {
            val input = row.fields("hub_supports_rtc", "node_capabilities", "signal_route", "signal")
            val expected = row.fields("legacy_preview_route", "negotiated_transport", "fallback", "routed", "http_status", "node_calls")
            assertEquals(expected, rtc("rolling_upgrade", input))
        }
        val machines = read("spec/fixtures/preview-rtc/machine-projection.json")
        for (row in cases(machines, "machine_projection", 3)) {
            val facts = row.fields("node_protocol", "node_capabilities", "module_features")
            val input = JsonObject(facts + ("required_feature" to JsonPrimitive("module.screen-share")))
            assertEquals(row.fields("preview_webrtc", "wire"), rtc("machine_projection", input))
        }
    }

    @Test fun completeTransitionHistory() {
        val timelines = read("spec/fixtures/preview-rtc/fsm-cases.json")
        for (row in cases(timelines, "fsm", 5)) {
            val steps = row.getValue("steps").jsonArray.map { it.jsonObject }
            val events = steps.map { it.fields("op", "at_ms", "epoch", "generation", "degrade_reason") }
            val input = JsonObject(row.fields("capable", "timeout_ms") + ("steps" to JsonArray(events)))
            var from = row.getValue("initial").jsonObject.getValue("state")
            var epoch: JsonElement = JsonPrimitive(0)
            var generation: JsonElement = JsonPrimitive(0)
            val expected = steps.map { step ->
                val accepted = step["accepted"] ?: JsonPrimitive(true)
                if (accepted.jsonPrimitive.boolean && "epoch" in step) {
                    epoch = step.getValue("epoch")
                    generation = step.getValue("generation")
                }
                val state = step.getValue("state")
                val output = buildJsonObject {
                    put("from", from)
                    put("state", state)
                    put("reason", step["reason"] ?: JsonPrimitive(""))
                    put("accepted", accepted)
                    put("changed", step["changed"] ?: JsonPrimitive(from != state))
                    put("epoch", epoch)
                    put("generation", generation)
                }
                from = state
                output
            }
            assertEquals(JsonObject(row.fields("initial") + ("steps" to JsonArray(expected))), rtc("fsm", input))
        }
    }

    @Test fun everyEventAndBinaryFrame() {
        val doc = read("spec/fixtures/preview-rtc/datachannel.json")
        assertEquals(JsonPrimitive(65536), doc.getValue("max_message_bytes"))
        val tags = listOf("mouse", "wheel", "key", "text", "cmd", "nav", "reload", "back", "forward",
            "select_choose", "select_close", "dialog", "resize", "degrade", "heartbeat")
        for (row in cases(doc, "datachannel", 29)) {
            val input = row.fields("channel", "payload")
            val result = rtc("datachannel", input)
            validation(row, result)
            val encoded = rtc("encode", input)
            if (!row.flag("valid")) {
                assertEquals(result, encoded)
                continue
            }
            assertEquals(setOf("channel", "frame_hex"), encoded.keys)
            assertEquals(input.getValue("channel"), encoded.getValue("channel"))
            val hex = encoded.getValue("frame_hex").jsonPrimitive.content
            val bytes = hex.chunked(2).map { it.toInt(16).toByte() }.toByteArray()
            val payload = input.getValue("payload")
            assertEquals(1, bytes[0].toInt())
            assertEquals(tags.indexOf(payload.jsonObject.getValue("t").jsonPrimitive.content) + 1, bytes[1].toInt())
            assertEquals(bytes.size - 6, ByteBuffer.wrap(bytes).getInt(2))
            assertEquals(payload.toString(), bytes.decodeToString(6))
            assertEquals(input.fields("payload"), rtc("decode", encoded))
        }
    }

    @Test fun driftFingerprintAndLegacyJson() {
        val doc = read("spec/fixtures/settings-meta/cases.json")
        val fingerprint = doc.getValue("fingerprint").jsonObject
        val entries = fingerprint.getValue("keys").jsonArray
        val hash = fingerprint.getValue("hash")
        val schema = doc.getValue("schema")
        fun view(keys: List<JsonElement>) = JsonObject(mapOf("keys" to JsonArray(keys), "schema" to schema))
        fun call(op: String, input: JsonElement) = Json.parseToJsonElement(NativeBridge.projectSettingsMeta(request(op, input)))
        assertEquals(hash, call("fingerprint", view(entries)))
        val legacy = doc.getValue("legacy_setting")
        assertEquals(legacy.toString(), NativeBridge.projectSettingsMeta(request("legacy_setting", legacy)))
        for (row in cases(doc, "settings_meta", 8)) {
            val report = row["report"]?.jsonArray.orEmpty()
            val replaced = row["drop"]?.jsonArray.orEmpty() + report.map { it.jsonObject.getValue("key") }
            val keys = entries.filterNot { it.jsonObject.getValue("key") in replaced } + report
            val input = buildJsonObject {
                put("enabled", JsonPrimitive(!row.flag("disabled")))
                put("catalog", JsonObject(mapOf("schema" to schema, "entries" to entries)))
                if (!row.flag("legacy")) put("client", view(if (row.flag("reverse")) keys.reversed() else keys))
            }
            val expected = row["expected"]?.let { JsonObject(it.jsonObject + ("catalog_hash" to hash)) } ?: JsonNull
            assertEquals(expected, call("compare", input))
        }
    }

    @Test fun statesKeepUnavailableSeparateFromStopped() {
        val states = read("spec/fixtures/organization-snapshot/state-mapping.json")
        for (row in cases(states, "organization_state", 14)) {
            val result = NativeBridge.projectOrganizationState(row.getValue("input").toString())
            assertEquals(row.getValue("expected"), Json.parseToJsonElement(result))
        }
    }

    @Test fun checkedCallsRefuseBadEnvelopesAndRecover() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        fun check(call: (String?) -> String, raw: String, duplicate: String) {
            val expected = call(raw)
            assertTrue(expected.isNotEmpty())
            val atLimit = raw + " ".repeat(512 * 1024 - raw.toByteArray().size)
            assertEquals(expected, call(atLimit))
            for (bad in listOf(null, "", "{", "null", "{}", "[]", "\uD800", "$raw{}", "$atLimit ", duplicate)) {
                assertEquals("", call(bad))
            }
            assertEquals(expected, call(raw))
        }
        check(NativeBridge::projectPreviewRtc, """{"operation":"datachannel","input":{"channel":"input","payload":{"t":"text","text":"🌿"}}}""",
            """{"operation":"signaling","operation":"signaling","input":{}}""")
        check(NativeBridge::projectSettingsMeta, """{"operation":"fingerprint","input":{"schema":1,"keys":[{"key":"🌿"}]}}""",
            """{"operation":"fingerprint","input":{"schema":1,"keys":[{"key":"a"},{"key":"a"}]}}""")
        check(NativeBridge::projectOrganizationState, """{"machine_status":"stale","session_state":"🌿"}""",
            """{"machine_status":"available","machine_status":"offline"}""")
    }
}
