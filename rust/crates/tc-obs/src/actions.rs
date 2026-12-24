//! Typed OBS WebSocket v5 discovery, scene, transform, audio, media, transition, and output helpers.

use std::collections::HashMap;
use std::time::Duration;

use serde_json::{json, Map, Value};

use crate::client::{Client, Event};
use crate::error::ObsError;

/// Scene item (or nested group child) inside an OBS scene.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct SceneItemInfo {
    pub scene_name: String,
    pub source_name: String,
    pub scene_item_id: i64,
    pub enabled: bool,
    pub is_group: bool,
    pub group_name: String,
}

/// OBS audio/media/text/browser input source.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct InputInfo {
    pub name: String,
    pub kind: String,
}

/// Filter attached to an OBS source or scene.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct FilterInfo {
    pub name: String,
    pub kind: String,
    pub enabled: bool,
}

/// Writable OBS scene item transform parameters plus read-only geometry metadata.
#[derive(Debug, Clone, PartialEq, Default)]
pub struct SceneItemTransform {
    pub position_x: f64,
    pub position_y: f64,
    pub rotation: f64,
    pub scale_x: f64,
    pub scale_y: f64,
    pub crop_left: f64,
    pub crop_right: f64,
    pub crop_top: f64,
    pub crop_bottom: f64,

    // Read-only / geometry metadata returned by OBS GetSceneItemTransform.
    pub source_width: f64,
    pub source_height: f64,
    pub width: f64,
    pub height: f64,
    pub alignment: i32,
    pub bounds_type: String,
    pub bounds_width: f64,
    pub bounds_height: f64,
}

/// Thread-safe snapshot of cached OBS scenes, inputs, transitions, and active scenes.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct DiscoverySnapshot {
    pub current_scene: String,
    pub previous_scene: String,
    pub scenes: Vec<String>,
    pub inputs: Vec<InputInfo>,
    pub transitions: Vec<String>,
}

#[derive(Default)]
pub(crate) struct ClientState {
    current_program_scene: String,
    previous_program_scene: String,
    current_preview_scene: String,
    scenes: Vec<String>,
    inputs: Vec<InputInfo>,
    transitions: Vec<String>,
    scene_items: HashMap<String, Vec<SceneItemInfo>>,
    zoom_baselines: HashMap<String, SceneItemTransform>,
    input_muted: HashMap<String, bool>,
    stream_active: bool,
    stream_known: bool,
    record_active: bool,
    record_known: bool,
}

impl Client {
    pub(crate) async fn hydrate_discovery(&self) {
        if !self.is_connected() {
            return;
        }
        let deadline = tokio::time::Instant::now() + Duration::from_secs(5);
        let _ = tokio::time::timeout_at(deadline, self.list_scenes(true)).await;
        if let Ok(Ok(inputs)) = tokio::time::timeout_at(deadline, self.list_inputs(true)).await {
            for inp in inputs {
                if tokio::time::Instant::now() >= deadline || !self.is_connected() {
                    break;
                }
                let _ = tokio::time::timeout_at(deadline, self.get_input_mute(&inp.name)).await;
            }
        }
        let _ = tokio::time::timeout_at(deadline, self.list_transitions(true)).await;
        if let Ok(Ok(active)) =
            tokio::time::timeout_at(deadline, self.call("GetStreamStatus", None)).await
        {
            self.set_cached_stream_active_if_unknown(bool_map_val(&active, "outputActive", false));
        }
        if let Ok(Ok(active)) =
            tokio::time::timeout_at(deadline, self.call("GetRecordStatus", None)).await
        {
            self.set_cached_record_active_if_unknown(bool_map_val(&active, "outputActive", false));
        }
        if self.is_connected() && self.has_event_callback() {
            let mut data = Map::new();
            data.insert("address".to_string(), Value::String(self.status().address));
            self.emit_event_inline(Event {
                event_type: "Connected".to_string(),
                data,
            });
        }
    }

    fn set_cached_input_mute(&self, input_name: &str, muted: bool) {
        let input = input_name.trim();
        if input.is_empty() {
            return;
        }
        let mut st = self.state().write();
        if let Some(existing) = st
            .input_muted
            .keys()
            .find(|k| k.eq_ignore_ascii_case(input))
            .cloned()
        {
            st.input_muted.insert(existing, muted);
            return;
        }
        st.input_muted.insert(input.to_string(), muted);
    }

    pub(crate) fn apply_event_state(&self, ev: &Event) {
        let mut st = self.state().write();
        match ev.event_type.as_str() {
            "CurrentProgramSceneChanged" => {
                let next = string_map_val(&ev.data, "sceneName").trim().to_string();
                if !next.is_empty() && next != st.current_program_scene {
                    if !st.current_program_scene.is_empty() {
                        st.previous_program_scene = st.current_program_scene.clone();
                    }
                    st.current_program_scene = next;
                }
            }
            "CurrentPreviewSceneChanged" => {
                let next = string_map_val(&ev.data, "sceneName").trim().to_string();
                if !next.is_empty() {
                    st.current_preview_scene = next;
                }
            }
            "SceneListChanged" => {
                let mut scenes = extract_names(ev.data.get("scenes"), "sceneName");
                scenes.reverse();
                st.scenes = scenes;
            }
            "SceneItemCreated" | "SceneItemRemoved" => {
                let scene = string_map_val(&ev.data, "sceneName").trim().to_string();
                if !scene.is_empty() {
                    st.scene_items.remove(&scene);
                }
            }
            "InputMuteStateChanged" => {
                let input = string_map_val(&ev.data, "inputName").trim().to_string();
                if !input.is_empty() {
                    let muted = bool_map_val(&ev.data, "inputMuted", false);
                    if let Some(existing) = st
                        .input_muted
                        .keys()
                        .find(|k| k.eq_ignore_ascii_case(&input))
                        .cloned()
                    {
                        st.input_muted.insert(existing, muted);
                    } else {
                        st.input_muted.insert(input, muted);
                    }
                }
            }
            "InputCreated" => {
                st.inputs.clear();
            }
            "InputRemoved" => {
                st.inputs.clear();
                let input = string_map_val(&ev.data, "inputName").trim().to_string();
                if !input.is_empty() {
                    st.input_muted
                        .retain(|k, _| !k.eq_ignore_ascii_case(&input));
                }
            }
            "InputNameChanged" => {
                st.inputs.clear();
                let old_name = string_map_val(&ev.data, "oldInputName").trim().to_string();
                let new_name = string_map_val(&ev.data, "inputName").trim().to_string();
                if !old_name.is_empty() && !new_name.is_empty() {
                    if let Some(existing) = st
                        .input_muted
                        .keys()
                        .find(|k| k.eq_ignore_ascii_case(&old_name))
                        .cloned()
                    {
                        if let Some(muted) = st.input_muted.remove(&existing) {
                            st.input_muted.insert(new_name, muted);
                        }
                    }
                }
            }
            "StreamStateChanged" => {
                st.stream_active = bool_map_val(&ev.data, "outputActive", false);
                st.stream_known = true;
            }
            "RecordStateChanged" => {
                st.record_active = bool_map_val(&ev.data, "outputActive", false);
                st.record_known = true;
            }
            _ => {}
        }
    }

    /// Returns a thread-safe copy of cached OBS discovery state.
    pub fn discovery_snapshot(&self) -> DiscoverySnapshot {
        let st = self.state().read();
        DiscoverySnapshot {
            current_scene: st.current_program_scene.clone(),
            previous_scene: st.previous_program_scene.clone(),
            scenes: st.scenes.clone(),
            inputs: st.inputs.clone(),
            transitions: st.transitions.clone(),
        }
    }

    /// Returns the cached current program scene name.
    pub fn current_program_scene(&self) -> String {
        self.state().read().current_program_scene.clone()
    }

    /// Returns the cached previous program scene name.
    pub fn previous_program_scene(&self) -> String {
        self.state().read().previous_program_scene.clone()
    }

    /// Returns the cached current Studio Mode preview scene name.
    pub fn current_preview_scene(&self) -> String {
        self.state().read().current_preview_scene.clone()
    }

    /// Returns the cached current program scene name, or queries OBS if connected and uncached.
    pub async fn resolve_current_program_scene(&self) -> String {
        let cur = self.current_program_scene();
        if !cur.is_empty() {
            return cur;
        }
        if !self.is_connected() {
            return String::new();
        }
        let Ok(resp) = self.call("GetCurrentProgramScene", None).await else {
            return String::new();
        };
        let mut scene = string_map_val(&resp, "currentProgramSceneName")
            .trim()
            .to_string();
        if scene.is_empty() {
            scene = string_map_val(&resp, "sceneName").trim().to_string();
        }
        if !scene.is_empty() {
            self.state().write().current_program_scene = scene.clone();
        }
        scene
    }

    /// Returns OBS scenes in top-to-bottom UI order.
    pub async fn list_scenes(&self, refresh: bool) -> Result<Vec<String>, ObsError> {
        if !refresh {
            let cached = self.state().read().scenes.clone();
            if !cached.is_empty() {
                return Ok(cached);
            }
        }

        let resp = self.call("GetSceneList", None).await?;
        let mut scenes = extract_names(resp.get("scenes"), "sceneName");
        scenes.reverse();

        {
            let mut st = self.state().write();
            st.scenes = scenes.clone();
            let cur = string_map_val(&resp, "currentProgramSceneName")
                .trim()
                .to_string();
            if !cur.is_empty() {
                if !st.current_program_scene.is_empty() && st.current_program_scene != cur {
                    st.previous_program_scene = st.current_program_scene.clone();
                }
                st.current_program_scene = cur;
            }
            let prev = string_map_val(&resp, "currentPreviewSceneName")
                .trim()
                .to_string();
            if !prev.is_empty() {
                st.current_preview_scene = prev;
            }
        }

        Ok(scenes)
    }

    /// Returns scene items (plus nested group children) in top-to-bottom UI order.
    /// When `scene_name` is empty, the current program scene is used.
    pub async fn list_scene_items(
        &self,
        scene_name: &str,
        refresh: bool,
    ) -> Result<Vec<SceneItemInfo>, ObsError> {
        let mut scene = scene_name.trim().to_string();
        if scene.is_empty() {
            scene = self.current_program_scene();
            if scene.is_empty() {
                let resp = self.call("GetCurrentProgramScene", None).await?;
                scene = string_map_val(&resp, "currentProgramSceneName")
                    .trim()
                    .to_string();
                if scene.is_empty() {
                    scene = string_map_val(&resp, "sceneName").trim().to_string();
                }
                if !scene.is_empty() {
                    self.state().write().current_program_scene = scene.clone();
                }
            }
        }
        if scene.is_empty() {
            return Err(ObsError::InvalidInput(
                "unable to determine target OBS scene".to_string(),
            ));
        }

        if !refresh {
            if let Some(cached) = self.state().read().scene_items.get(&scene) {
                if !cached.is_empty() {
                    return Ok(cached.clone());
                }
            }
        }

        let resp = self
            .call(
                "GetSceneItemList",
                Some(json_obj(json!({ "sceneName": scene }))),
            )
            .await?;
        let mut items = parse_scene_item_list(resp.get("sceneItems"), &scene, "");
        items.reverse();

        let mut expanded = Vec::with_capacity(items.len());
        for it in items {
            let is_group = it.is_group;
            let src = it.source_name.clone();
            expanded.push(it);
            if is_group && !src.is_empty() {
                if let Ok(grp_resp) = self
                    .call(
                        "GetGroupSceneItemList",
                        Some(json_obj(json!({ "sceneName": src }))),
                    )
                    .await
                {
                    let mut children =
                        parse_scene_item_list(grp_resp.get("sceneItems"), &scene, &src);
                    children.reverse();
                    expanded.extend(children);
                }
            }
        }

        self.state()
            .write()
            .scene_items
            .insert(scene, expanded.clone());

        Ok(expanded)
    }

    /// Returns all OBS inputs (audio, media, text, browser, video capture, etc.).
    pub async fn list_inputs(&self, refresh: bool) -> Result<Vec<InputInfo>, ObsError> {
        if !refresh {
            let cached = self.state().read().inputs.clone();
            if !cached.is_empty() {
                return Ok(cached);
            }
        }

        let resp = self.call("GetInputList", None).await?;
        let mut inputs = Vec::new();
        if let Some(arr) = resp.get("inputs").and_then(Value::as_array) {
            for raw in arr {
                let Some(m) = raw.as_object() else {
                    continue;
                };
                let name = string_map_val(m, "inputName").trim().to_string();
                if name.is_empty() {
                    continue;
                }
                inputs.push(InputInfo {
                    name,
                    kind: string_map_val(m, "inputKind").trim().to_string(),
                });
            }
        }

        self.state().write().inputs = inputs.clone();
        Ok(inputs)
    }

    /// Returns available OBS scene transition names.
    pub async fn list_transitions(&self, refresh: bool) -> Result<Vec<String>, ObsError> {
        if !refresh {
            let cached = self.state().read().transitions.clone();
            if !cached.is_empty() {
                return Ok(cached);
            }
        }

        let resp = self.call("GetSceneTransitionList", None).await?;
        let transitions = extract_names(resp.get("transitions"), "transitionName");
        self.state().write().transitions = transitions.clone();
        Ok(transitions)
    }

    /// Returns all filters attached to an OBS source, input, or scene.
    pub async fn list_source_filters(
        &self,
        source_name: &str,
    ) -> Result<Vec<FilterInfo>, ObsError> {
        let src = source_name.trim();
        if src.is_empty() {
            return Err(ObsError::InvalidInput("sourceName is required".to_string()));
        }
        let resp = self
            .call(
                "GetSourceFilterList",
                Some(json_obj(json!({ "sourceName": src }))),
            )
            .await?;
        let mut filters = Vec::new();
        if let Some(arr) = resp.get("filters").and_then(Value::as_array) {
            for raw in arr {
                let Some(m) = raw.as_object() else {
                    continue;
                };
                let name = string_map_val(m, "filterName").trim().to_string();
                if name.is_empty() {
                    continue;
                }
                filters.push(FilterInfo {
                    name,
                    kind: string_map_val(m, "filterKind").trim().to_string(),
                    enabled: bool_map_val(m, "filterEnabled", false),
                });
            }
        }
        Ok(filters)
    }

    async fn resolve_scene_item(
        &self,
        scene_name: &str,
        source_name: &str,
    ) -> Result<(String, i64), ObsError> {
        let mut scene = scene_name.trim().to_string();
        let source = source_name.trim();
        if source.is_empty() {
            return Err(ObsError::InvalidInput("sourceName is required".to_string()));
        }
        if scene.is_empty() {
            scene = self.current_program_scene();
            if scene.is_empty() {
                let resp = self.call("GetCurrentProgramScene", None).await?;
                scene = string_map_val(&resp, "currentProgramSceneName")
                    .trim()
                    .to_string();
                if scene.is_empty() {
                    scene = string_map_val(&resp, "sceneName").trim().to_string();
                }
            }
        }
        if scene.is_empty() {
            return Err(ObsError::InvalidInput(
                "target OBS scene is empty and no current scene is known".to_string(),
            ));
        }

        if let Ok(id_data) = self
            .call(
                "GetSceneItemId",
                Some(json_obj(json!({
                    "sceneName": scene,
                    "sourceName": source,
                }))),
            )
            .await
        {
            let id = int_map_val(&id_data, "sceneItemId", 0);
            if id > 0 {
                return Ok((scene, id));
            }
        }

        if let Ok(items) = self.list_scene_items(&scene, true).await {
            if let Some(it) = items
                .iter()
                .find(|it| it.source_name == source && it.scene_item_id > 0)
            {
                let container = if it.group_name.is_empty() {
                    scene
                } else {
                    it.group_name.clone()
                };
                return Ok((container, it.scene_item_id));
            }
            if let Some(it) = items
                .iter()
                .find(|it| it.source_name.eq_ignore_ascii_case(source) && it.scene_item_id > 0)
            {
                let container = if it.group_name.is_empty() {
                    scene
                } else {
                    it.group_name.clone()
                };
                return Ok((container, it.scene_item_id));
            }
        }

        Err(ObsError::SceneItemNotFound {
            scene_name: scene,
            source_name: source.to_string(),
        })
    }

    /// Retrieves the current transform for `source_name` inside `scene_name` (or current program scene).
    pub async fn get_scene_item_transform(
        &self,
        scene_name: &str,
        source_name: &str,
    ) -> Result<SceneItemTransform, ObsError> {
        let (container, item_id) = self.resolve_scene_item(scene_name, source_name).await?;
        let resp = self
            .call(
                "GetSceneItemTransform",
                Some(json_obj(json!({
                    "sceneName": container,
                    "sceneItemId": item_id,
                }))),
            )
            .await?;
        let raw = resp
            .get("sceneItemTransform")
            .and_then(Value::as_object)
            .unwrap_or(&resp);
        Ok(SceneItemTransform {
            position_x: float_map_val(raw, "positionX", 0.0),
            position_y: float_map_val(raw, "positionY", 0.0),
            rotation: float_map_val(raw, "rotation", 0.0),
            scale_x: float_map_val(raw, "scaleX", 1.0),
            scale_y: float_map_val(raw, "scaleY", 1.0),
            crop_left: float_map_val(raw, "cropLeft", 0.0),
            crop_right: float_map_val(raw, "cropRight", 0.0),
            crop_top: float_map_val(raw, "cropTop", 0.0),
            crop_bottom: float_map_val(raw, "cropBottom", 0.0),
            source_width: float_map_val(raw, "sourceWidth", 0.0),
            source_height: float_map_val(raw, "sourceHeight", 0.0),
            width: float_map_val(raw, "width", 0.0),
            height: float_map_val(raw, "height", 0.0),
            alignment: int_map_val(raw, "alignment", 5) as i32,
            bounds_type: string_map_val(raw, "boundsType").to_string(),
            bounds_width: float_map_val(raw, "boundsWidth", 0.0),
            bounds_height: float_map_val(raw, "boundsHeight", 0.0),
        })
    }

    /// Switches OBS's active program scene.
    pub async fn set_current_program_scene(&self, scene_name: &str) -> Result<(), ObsError> {
        let scene = scene_name.trim();
        if scene.is_empty() {
            return Err(ObsError::InvalidInput("sceneName is required".to_string()));
        }
        self.call(
            "SetCurrentProgramScene",
            Some(json_obj(json!({ "sceneName": scene }))),
        )
        .await?;
        let mut st = self.state().write();
        if !st.current_program_scene.is_empty() && st.current_program_scene != scene {
            st.previous_program_scene = st.current_program_scene.clone();
        }
        st.current_program_scene = scene.to_string();
        Ok(())
    }

    /// Switches OBS's preview scene (Studio Mode).
    pub async fn set_current_preview_scene(&self, scene_name: &str) -> Result<(), ObsError> {
        let scene = scene_name.trim();
        if scene.is_empty() {
            return Err(ObsError::InvalidInput("sceneName is required".to_string()));
        }
        self.call(
            "SetCurrentPreviewScene",
            Some(json_obj(json!({ "sceneName": scene }))),
        )
        .await?;
        self.state().write().current_preview_scene = scene.to_string();
        Ok(())
    }

    /// Switches OBS's active program scene back to the previously active scene.
    pub async fn switch_to_previous_scene(&self) -> Result<(), ObsError> {
        let prev = self.previous_program_scene();
        if prev.is_empty() {
            return Err(ObsError::InvalidInput(
                "no previous OBS scene recorded yet".to_string(),
            ));
        }
        self.set_current_program_scene(&prev).await
    }

    /// Resolves `source_name` inside `scene_name` and sets its visibility.
    pub async fn set_scene_item_enabled(
        &self,
        scene_name: &str,
        source_name: &str,
        enabled: bool,
    ) -> Result<(), ObsError> {
        let (container, item_id) = self.resolve_scene_item(scene_name, source_name).await?;
        self.call(
            "SetSceneItemEnabled",
            Some(json_obj(json!({
                "sceneName": container,
                "sceneItemId": item_id,
                "sceneItemEnabled": enabled,
            }))),
        )
        .await?;
        Ok(())
    }

    /// Sets or toggles visibility of `source_name` inside `scene_name` (`"show"`, `"hide"`, or `"toggle"`).
    pub async fn set_scene_item_enabled_mode(
        &self,
        scene_name: &str,
        source_name: &str,
        mode: &str,
    ) -> Result<(), ObsError> {
        let (container, item_id) = self.resolve_scene_item(scene_name, source_name).await?;
        let desired = match mode.trim().to_ascii_lowercase().as_str() {
            "show" | "enable" | "true" => true,
            "hide" | "disable" | "false" => false,
            _ => {
                let resp = self
                    .call(
                        "GetSceneItemEnabled",
                        Some(json_obj(json!({
                            "sceneName": container,
                            "sceneItemId": item_id,
                        }))),
                    )
                    .await?;
                !bool_map_val(&resp, "sceneItemEnabled", false)
            }
        };
        self.call(
            "SetSceneItemEnabled",
            Some(json_obj(json!({
                "sceneName": container,
                "sceneItemId": item_id,
                "sceneItemEnabled": desired,
            }))),
        )
        .await?;
        Ok(())
    }

    /// Sets or toggles a filter on a source or scene (`"enable"`, `"disable"`, or `"toggle"`).
    pub async fn set_source_filter_enabled_mode(
        &self,
        source_name: &str,
        filter_name: &str,
        mode: &str,
    ) -> Result<(), ObsError> {
        let src = source_name.trim();
        let flt = filter_name.trim();
        if src.is_empty() || flt.is_empty() {
            return Err(ObsError::InvalidInput(
                "sourceName and filterName are required".to_string(),
            ));
        }
        let desired = match mode.trim().to_ascii_lowercase().as_str() {
            "enable" | "show" | "true" => true,
            "disable" | "hide" | "false" => false,
            _ => {
                let resp = self
                    .call(
                        "GetSourceFilter",
                        Some(json_obj(json!({
                            "sourceName": src,
                            "filterName": flt,
                        }))),
                    )
                    .await?;
                !bool_map_val(&resp, "filterEnabled", false)
            }
        };
        self.call(
            "SetSourceFilterEnabled",
            Some(json_obj(json!({
                "sourceName": src,
                "filterName": flt,
                "filterEnabled": desired,
            }))),
        )
        .await?;
        Ok(())
    }

    /// Applies writable transform properties to `source_name` inside `scene_name`.
    pub async fn set_scene_item_transform(
        &self,
        scene_name: &str,
        source_name: &str,
        tr: &SceneItemTransform,
    ) -> Result<(), ObsError> {
        self.set_scene_item_transform_fields(scene_name, source_name, writable_transform_map(tr))
            .await
    }

    /// Applies a partial map of writable OBS scene item transform fields.
    pub async fn set_scene_item_transform_fields(
        &self,
        scene_name: &str,
        source_name: &str,
        fields: Map<String, Value>,
    ) -> Result<(), ObsError> {
        if fields.is_empty() {
            return Ok(());
        }
        let (container, item_id) = self.resolve_scene_item(scene_name, source_name).await?;
        self.call(
            "SetSceneItemTransform",
            Some(json_obj(json!({
                "sceneName": container,
                "sceneItemId": item_id,
                "sceneItemTransform": fields,
            }))),
        )
        .await?;
        Ok(())
    }

    /// Scales `source_name` around its current visual center by `factor`, saving the original
    /// transform on first zoom so [`Self::reset_scene_item_transform`] can restore it cleanly.
    pub async fn zoom_scene_item(
        &self,
        scene_name: &str,
        source_name: &str,
        factor: f64,
    ) -> Result<(), ObsError> {
        let mut factor = if !factor.is_finite() || factor <= 0.0 {
            1.25
        } else {
            factor
        };
        factor = factor.clamp(0.1, 20.0);

        let (container, item_id) = self.resolve_scene_item(scene_name, source_name).await?;
        let cur = self
            .get_scene_item_transform(&container, source_name)
            .await?;

        let key = format!("{container}\0{item_id}");
        {
            let mut st = self.state().write();
            st.zoom_baselines.entry(key).or_insert_with(|| cur.clone());
        }

        let delta_w = cur.width * (factor - 1.0);
        let delta_h = cur.height * (factor - 1.0);
        let mut new_pos_x = cur.position_x;
        if cur.alignment & 1 != 0 {
            new_pos_x = cur.position_x - delta_w / 2.0;
        } else if cur.alignment & 2 != 0 {
            new_pos_x = cur.position_x + delta_w / 2.0;
        }
        let mut new_pos_y = cur.position_y;
        if cur.alignment & 4 != 0 {
            new_pos_y = cur.position_y - delta_h / 2.0;
        } else if cur.alignment & 8 != 0 {
            new_pos_y = cur.position_y + delta_h / 2.0;
        }

        let mut fields = Map::new();
        fields.insert("positionX".to_string(), json!(new_pos_x));
        fields.insert("positionY".to_string(), json!(new_pos_y));
        if !cur.bounds_type.is_empty()
            && cur.bounds_type != "OBS_BOUNDS_NONE"
            && cur.bounds_width > 0.0
            && cur.bounds_height > 0.0
        {
            fields.insert("boundsWidth".to_string(), json!(cur.bounds_width * factor));
            fields.insert(
                "boundsHeight".to_string(),
                json!(cur.bounds_height * factor),
            );
        } else {
            fields.insert("scaleX".to_string(), json!(cur.scale_x * factor));
            fields.insert("scaleY".to_string(), json!(cur.scale_y * factor));
        }

        self.call(
            "SetSceneItemTransform",
            Some(json_obj(json!({
                "sceneName": container,
                "sceneItemId": item_id,
                "sceneItemTransform": fields,
            }))),
        )
        .await?;
        Ok(())
    }

    /// Restores a previously saved zoom baseline if one exists, or resets scale/rotation/crop
    /// to default 1.0/0.0 values.
    pub async fn reset_scene_item_transform(
        &self,
        scene_name: &str,
        source_name: &str,
    ) -> Result<(), ObsError> {
        let (container, item_id) = self.resolve_scene_item(scene_name, source_name).await?;
        let key = format!("{container}\0{item_id}");
        let baseline = self.state().write().zoom_baselines.remove(&key);

        let fields = match baseline {
            Some(tr) => writable_transform_map(&tr),
            None => json_obj(json!({
                "scaleX": 1.0,
                "scaleY": 1.0,
                "rotation": 0.0,
                "cropLeft": 0.0,
                "cropRight": 0.0,
                "cropTop": 0.0,
                "cropBottom": 0.0,
            })),
        };

        self.call(
            "SetSceneItemTransform",
            Some(json_obj(json!({
                "sceneName": container,
                "sceneItemId": item_id,
                "sceneItemTransform": fields,
            }))),
        )
        .await?;
        Ok(())
    }

    /// Returns the cached mute state for `input_name`, or queries OBS if connected and uncached.
    pub async fn resolve_input_mute(&self, input_name: &str) -> Option<bool> {
        let input = input_name.trim();
        if input.is_empty() {
            return None;
        }
        {
            let st = self.state().read();
            if let Some(&val) = st.input_muted.get(input) {
                return Some(val);
            }
            if let Some((_, &val)) = st
                .input_muted
                .iter()
                .find(|(k, _)| k.eq_ignore_ascii_case(input))
            {
                return Some(val);
            }
        }
        if !self.is_connected() {
            return None;
        }
        self.get_input_mute(input).await.ok()
    }

    /// Queries the current mute state of an OBS audio input source.
    pub async fn get_input_mute(&self, input_name: &str) -> Result<bool, ObsError> {
        let input = input_name.trim();
        if input.is_empty() {
            return Err(ObsError::InvalidInput("inputName is required".to_string()));
        }
        let resp = self
            .call(
                "GetInputMute",
                Some(json_obj(json!({ "inputName": input }))),
            )
            .await?;
        let muted = bool_map_val(&resp, "inputMuted", false);
        self.set_cached_input_mute(input, muted);
        Ok(muted)
    }

    /// Sets mute state on an OBS audio input source.
    pub async fn set_input_mute(&self, input_name: &str, muted: bool) -> Result<(), ObsError> {
        let input = input_name.trim();
        if input.is_empty() {
            return Err(ObsError::InvalidInput("inputName is required".to_string()));
        }
        self.call(
            "SetInputMute",
            Some(json_obj(json!({
                "inputName": input,
                "inputMuted": muted,
            }))),
        )
        .await?;
        self.set_cached_input_mute(input, muted);
        Ok(())
    }

    /// Sets or toggles mute state on an OBS audio input (`"mute"`, `"unmute"`, or `"toggle"`).
    pub async fn set_input_mute_mode(&self, input_name: &str, mode: &str) -> Result<(), ObsError> {
        let input = input_name.trim();
        if input.is_empty() {
            return Err(ObsError::InvalidInput("inputName is required".to_string()));
        }
        match mode.trim().to_ascii_lowercase().as_str() {
            "mute" | "true" => self.set_input_mute(input, true).await,
            "unmute" | "false" => self.set_input_mute(input, false).await,
            _ => {
                let resp = self
                    .call(
                        "ToggleInputMute",
                        Some(json_obj(json!({ "inputName": input }))),
                    )
                    .await?;
                if let Some(muted) = resp.get("inputMuted").and_then(Value::as_bool) {
                    self.set_cached_input_mute(input, muted);
                }
                Ok(())
            }
        }
    }

    /// Sets or steps an OBS input's volume using OBS's perceptual cubic fader curve (0–100%).
    pub async fn set_input_volume_pct(
        &self,
        input_name: &str,
        mut volume_pct: f64,
        relative: bool,
    ) -> Result<(), ObsError> {
        let input = input_name.trim();
        if input.is_empty() {
            return Err(ObsError::InvalidInput("inputName is required".to_string()));
        }
        if !volume_pct.is_finite() {
            volume_pct = 0.0;
        }

        let mut target_pct = volume_pct;
        if relative {
            let resp = self
                .call(
                    "GetInputVolume",
                    Some(json_obj(json!({ "inputName": input }))),
                )
                .await?;
            let cur_pct = extract_input_volume_pct(&resp).unwrap_or(0.0);
            target_pct = cur_pct + volume_pct;
        }
        target_pct = target_pct.clamp(0.0, 100.0);

        self.call(
            "SetInputVolume",
            Some(json_obj(json!({
                "inputName": input,
                "inputVolumeMul": fader_pct_to_mul(target_pct),
            }))),
        )
        .await?;
        Ok(())
    }

    /// Updates the text content of an OBS Text (GDI+ / FreeType2) input source.
    pub async fn set_text_source(&self, input_name: &str, text: &str) -> Result<(), ObsError> {
        let input = input_name.trim();
        if input.is_empty() {
            return Err(ObsError::InvalidInput("inputName is required".to_string()));
        }
        self.call(
            "SetInputSettings",
            Some(json_obj(json!({
                "inputName": input,
                "inputSettings": { "text": text },
                "overlay": true,
            }))),
        )
        .await?;
        Ok(())
    }

    /// Controls playback on an OBS media source (`"play"`, `"pause"`, `"restart"`, or `"stop"`).
    pub async fn trigger_media_action(
        &self,
        input_name: &str,
        action: &str,
    ) -> Result<(), ObsError> {
        let input = input_name.trim();
        if input.is_empty() {
            return Err(ObsError::InvalidInput("inputName is required".to_string()));
        }
        let media_action = match action.trim().to_ascii_lowercase().as_str() {
            "pause" => "OBS_WEBSOCKET_MEDIA_INPUT_ACTION_PAUSE",
            "restart" => "OBS_WEBSOCKET_MEDIA_INPUT_ACTION_RESTART",
            "stop" => "OBS_WEBSOCKET_MEDIA_INPUT_ACTION_STOP",
            _ => "OBS_WEBSOCKET_MEDIA_INPUT_ACTION_PLAY",
        };
        self.call(
            "TriggerMediaInputAction",
            Some(json_obj(json!({
                "inputName": input,
                "mediaAction": media_action,
            }))),
        )
        .await?;
        Ok(())
    }

    /// Switches the active OBS transition and optionally sets its duration in ms.
    pub async fn set_current_scene_transition(
        &self,
        transition_name: &str,
        duration_ms: i64,
    ) -> Result<(), ObsError> {
        let tr = transition_name.trim();
        if tr.is_empty() {
            return Err(ObsError::InvalidInput(
                "transitionName is required".to_string(),
            ));
        }
        self.call(
            "SetCurrentSceneTransition",
            Some(json_obj(json!({ "transitionName": tr }))),
        )
        .await?;
        if duration_ms > 0 {
            self.call(
                "SetCurrentSceneTransitionDuration",
                Some(json_obj(json!({ "transitionDuration": duration_ms }))),
            )
            .await?;
        }
        Ok(())
    }

    /// Triggers a Studio Mode transition or enables/disables/toggles Studio Mode.
    pub async fn studio_mode_action(&self, mode: &str) -> Result<(), ObsError> {
        match mode.trim().to_ascii_lowercase().as_str() {
            "enable" => {
                self.call(
                    "SetStudioModeEnabled",
                    Some(json_obj(json!({ "studioModeEnabled": true }))),
                )
                .await?;
            }
            "disable" => {
                self.call(
                    "SetStudioModeEnabled",
                    Some(json_obj(json!({ "studioModeEnabled": false }))),
                )
                .await?;
            }
            "toggle" => {
                let resp = self.call("GetStudioModeEnabled", None).await?;
                let next = !bool_map_val(&resp, "studioModeEnabled", false);
                self.call(
                    "SetStudioModeEnabled",
                    Some(json_obj(json!({ "studioModeEnabled": next }))),
                )
                .await?;
            }
            _ => {
                self.call("TriggerStudioModeTransition", None).await?;
            }
        }
        Ok(())
    }

    /// Executes an arbitrary OBS WebSocket v5 `request_type` with optional JSON `request_data`.
    pub async fn custom_request(
        &self,
        request_type: &str,
        request_data_json: &str,
    ) -> Result<Map<String, Value>, ObsError> {
        let req_type = request_type.trim();
        if req_type.is_empty() {
            return Err(ObsError::InvalidInput(
                "requestType is required".to_string(),
            ));
        }
        let trimmed = request_data_json.trim();
        let req_data = if trimmed.is_empty() || trimmed == "{}" {
            None
        } else {
            Some(serde_json::from_str::<Map<String, Value>>(trimmed)?)
        };
        self.call(req_type, req_data).await
    }

    fn set_cached_stream_active(&self, active: bool) {
        let mut st = self.state().write();
        st.stream_active = active;
        st.stream_known = true;
    }

    fn set_cached_stream_active_if_unknown(&self, active: bool) {
        let mut st = self.state().write();
        if !st.stream_known {
            st.stream_active = active;
            st.stream_known = true;
        }
    }

    fn set_cached_record_active(&self, active: bool) {
        let mut st = self.state().write();
        st.record_active = active;
        st.record_known = true;
    }

    fn set_cached_record_active_if_unknown(&self, active: bool) {
        let mut st = self.state().write();
        if !st.record_known {
            st.record_active = active;
            st.record_known = true;
        }
    }

    /// Queries whether OBS Studio is currently streaming and updates the cache.
    pub async fn get_stream_status(&self) -> Result<bool, ObsError> {
        let resp = self.call("GetStreamStatus", None).await?;
        let active = bool_map_val(&resp, "outputActive", false);
        self.set_cached_stream_active(active);
        Ok(active)
    }

    /// Queries whether OBS Studio is currently recording and updates the cache.
    pub async fn get_record_status(&self) -> Result<bool, ObsError> {
        let resp = self.call("GetRecordStatus", None).await?;
        let active = bool_map_val(&resp, "outputActive", false);
        self.set_cached_record_active(active);
        Ok(active)
    }

    /// Returns the cached OBS streaming state, or queries OBS if connected and uncached.
    pub async fn resolve_stream_active(&self) -> bool {
        if !self.is_connected() {
            return false;
        }
        {
            let st = self.state().read();
            if st.stream_known {
                return st.stream_active;
            }
        }
        self.get_stream_status().await.unwrap_or(false)
    }

    /// Returns the cached OBS recording state, or queries OBS if connected and uncached.
    pub async fn resolve_record_active(&self) -> bool {
        if !self.is_connected() {
            return false;
        }
        {
            let st = self.state().read();
            if st.record_known {
                return st.record_active;
            }
        }
        self.get_record_status().await.unwrap_or(false)
    }

    /// Toggles OBS recording output.
    pub async fn toggle_record(&self) -> Result<(), ObsError> {
        let resp = self.call("ToggleRecord", None).await?;
        if let Some(active) = resp.get("outputActive").and_then(Value::as_bool) {
            self.set_cached_record_active(active);
        }
        Ok(())
    }

    /// Toggles OBS streaming output.
    pub async fn toggle_stream(&self) -> Result<(), ObsError> {
        let resp = self.call("ToggleStream", None).await?;
        if let Some(active) = resp.get("outputActive").and_then(Value::as_bool) {
            self.set_cached_stream_active(active);
        }
        Ok(())
    }

    /// Starts OBS streaming output.
    pub async fn start_stream(&self) -> Result<(), ObsError> {
        self.call("StartStream", None).await?;
        self.set_cached_stream_active(true);
        Ok(())
    }

    /// Stops OBS streaming output.
    pub async fn stop_stream(&self) -> Result<(), ObsError> {
        self.call("StopStream", None).await?;
        self.set_cached_stream_active(false);
        Ok(())
    }

    /// Saves the active OBS replay buffer.
    pub async fn save_replay_buffer(&self) -> Result<(), ObsError> {
        self.call("SaveReplayBuffer", None).await?;
        Ok(())
    }

    /// Triggers OBS's `refreshnocache` button on a browser source input.
    pub async fn refresh_browser_source(&self, input_name: &str) -> Result<(), ObsError> {
        self.call(
            "PressInputPropertiesButton",
            Some(json_obj(json!({
                "inputName": input_name,
                "propertyName": "refreshnocache",
            }))),
        )
        .await?;
        Ok(())
    }
}

fn json_obj(value: Value) -> Map<String, Value> {
    match value {
        Value::Object(map) => map,
        _ => Map::new(),
    }
}

fn writable_transform_map(tr: &SceneItemTransform) -> Map<String, Value> {
    let mut m = json_obj(json!({
        "positionX": tr.position_x,
        "positionY": tr.position_y,
        "rotation": tr.rotation,
        "scaleX": tr.scale_x,
        "scaleY": tr.scale_y,
        "cropLeft": tr.crop_left,
        "cropRight": tr.crop_right,
        "cropTop": tr.crop_top,
        "cropBottom": tr.crop_bottom,
    }));
    if !tr.bounds_type.is_empty()
        && tr.bounds_type != "OBS_BOUNDS_NONE"
        && tr.bounds_width > 0.0
        && tr.bounds_height > 0.0
    {
        m.insert("boundsWidth".to_string(), json!(tr.bounds_width));
        m.insert("boundsHeight".to_string(), json!(tr.bounds_height));
    }
    m
}

fn parse_scene_item_list(
    raw: Option<&Value>,
    scene_name: &str,
    group_name: &str,
) -> Vec<SceneItemInfo> {
    let Some(arr) = raw.and_then(Value::as_array) else {
        return Vec::new();
    };
    let mut out = Vec::with_capacity(arr.len());
    for entry in arr {
        let Some(item) = entry.as_object() else {
            continue;
        };
        let src = string_map_val(item, "sourceName").trim().to_string();
        if src.is_empty() {
            continue;
        }
        out.push(SceneItemInfo {
            scene_name: scene_name.to_string(),
            source_name: src,
            scene_item_id: int_map_val(item, "sceneItemId", 0),
            enabled: bool_map_val(item, "sceneItemEnabled", true),
            is_group: bool_map_val(item, "isGroup", false),
            group_name: group_name.to_string(),
        });
    }
    out
}

fn extract_names(raw: Option<&Value>, key: &str) -> Vec<String> {
    let Some(arr) = raw.and_then(Value::as_array) else {
        return Vec::new();
    };
    let mut out = Vec::with_capacity(arr.len());
    for item in arr {
        let Some(m) = item.as_object() else {
            continue;
        };
        let name = string_map_val(m, key).trim();
        if !name.is_empty() {
            out.push(name.to_string());
        }
    }
    out
}

fn fader_pct_to_mul(pct: f64) -> f64 {
    if pct.is_nan() || pct <= 0.0 {
        return 0.0;
    }
    if pct >= 100.0 {
        return 1.0;
    }
    let def = pct.clamp(0.0, 100.0) / 100.0;
    def * def * def
}

fn mul_to_fader_pct(mul: f64) -> f64 {
    if mul.is_nan() || mul <= 0.0 {
        return 0.0;
    }
    if mul >= 1.0 {
        return 100.0;
    }
    (mul.cbrt() * 100.0 * 2.0).round() / 2.0
}

fn db_to_fader_pct(db: f64) -> f64 {
    if db.is_nan() || db <= -100.0 {
        return 0.0;
    }
    if db >= 0.0 {
        return 100.0;
    }
    mul_to_fader_pct(10_f64.powf(db / 20.0))
}

fn extract_input_volume_pct(m: &Map<String, Value>) -> Option<f64> {
    if let Some(raw_mul) = m.get("inputVolumeMul").filter(|v| !v.is_null()) {
        if let Some(mul) = numeric_value(raw_mul) {
            return Some(mul_to_fader_pct(mul));
        }
    }
    if let Some(raw_db) = m.get("inputVolumeDb") {
        if raw_db.is_null() {
            return Some(0.0);
        }
        if let Some(db) = numeric_value(raw_db) {
            return Some(db_to_fader_pct(db));
        }
    }
    None
}

fn numeric_value(v: &Value) -> Option<f64> {
    match v {
        Value::Number(n) => n.as_f64().filter(|f| f.is_finite()),
        Value::String(s) => s.trim().parse::<f64>().ok().filter(|f| f.is_finite()),
        _ => None,
    }
}

fn string_map_val<'a>(m: &'a Map<String, Value>, key: &str) -> &'a str {
    m.get(key).and_then(Value::as_str).unwrap_or("")
}

fn bool_map_val(m: &Map<String, Value>, key: &str, def: bool) -> bool {
    m.get(key).and_then(Value::as_bool).unwrap_or(def)
}

fn int_map_val(m: &Map<String, Value>, key: &str, def: i64) -> i64 {
    match m.get(key) {
        Some(Value::Number(n)) => n
            .as_i64()
            .or_else(|| n.as_f64().map(|f| f as i64))
            .unwrap_or(def),
        _ => def,
    }
}

fn float_map_val(m: &Map<String, Value>, key: &str, def: f64) -> f64 {
    match m.get(key) {
        Some(Value::Number(n)) => n.as_f64().unwrap_or(def),
        _ => def,
    }
}
