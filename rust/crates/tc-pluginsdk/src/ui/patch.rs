//! Declarative `UISnapshot` and `UIPatchBatch` constructors mirroring `pkg/pluginsdk/ui/patch.go`.

use tc_proto::plugin::v1 as pb;

pub fn snapshot(
    view_id: impl Into<String>,
    revision: u64,
    root: Option<pb::UiNode>,
) -> pb::UiSnapshot {
    pb::UiSnapshot {
        view_id: view_id.into(),
        revision,
        root,
    }
}

pub fn patch_batch(
    view_id: impl Into<String>,
    base_revision: u64,
    next_revision: u64,
    ops: Vec<pb::UiPatchOp>,
) -> pb::UiPatchBatch {
    pb::UiPatchBatch {
        view_id: view_id.into(),
        base_revision,
        revision: next_revision,
        ops,
    }
}

#[derive(Debug, Clone, Default)]
pub struct Props {
    pub hidden: Option<bool>,
    pub text: Option<String>,
    pub label: Option<String>,
    pub value: Option<String>,
    pub force_value: bool,
    pub number_value: Option<f64>,
    pub bool_value: Option<bool>,
    pub disabled: Option<bool>,
    pub tone: Option<pb::SemanticTone>,
    pub importance: Option<pb::ButtonImportance>,
    pub icon_name: Option<String>,
    pub image_url: Option<String>,
    pub tooltip: Option<String>,
    pub selected_tab_id: Option<String>,
    pub options: Vec<String>,
    pub replace_options: bool,
}

impl Props {
    pub fn hidden(mut self, hidden: bool) -> Self {
        self.hidden = Some(hidden);
        self
    }
    pub fn text(mut self, text: impl Into<String>) -> Self {
        self.text = Some(text.into());
        self
    }
    pub fn label(mut self, label: impl Into<String>) -> Self {
        self.label = Some(label.into());
        self
    }
    pub fn value(mut self, value: impl Into<String>) -> Self {
        self.value = Some(value.into());
        self
    }
    pub fn force_value(mut self, value: impl Into<String>) -> Self {
        self.value = Some(value.into());
        self.force_value = true;
        self
    }
    pub fn number(mut self, val: f64) -> Self {
        self.number_value = Some(val);
        self
    }
    pub fn bool_val(mut self, val: bool) -> Self {
        self.bool_value = Some(val);
        self
    }
    pub fn disabled(mut self, disabled: bool) -> Self {
        self.disabled = Some(disabled);
        self
    }
    pub fn tone(mut self, tone: pb::SemanticTone) -> Self {
        self.tone = Some(tone);
        self
    }
    pub fn importance(mut self, imp: pb::ButtonImportance) -> Self {
        self.importance = Some(imp);
        self
    }
    pub fn icon(mut self, icon_name: impl Into<String>) -> Self {
        self.icon_name = Some(icon_name.into());
        self
    }
    pub fn image_url(mut self, raw_url: impl Into<String>) -> Self {
        self.image_url = Some(raw_url.into());
        self
    }
    pub fn tooltip(mut self, tip: impl Into<String>) -> Self {
        self.tooltip = Some(tip.into());
        self
    }
    pub fn selected_tab(mut self, tab_id: impl Into<String>) -> Self {
        self.selected_tab_id = Some(tab_id.into());
        self
    }
    pub fn options<I, S>(mut self, options: I) -> Self
    where
        I: IntoIterator<Item = S>,
        S: Into<String>,
    {
        self.options = options.into_iter().map(Into::into).collect();
        self.replace_options = true;
        self
    }
}

pub fn set_props(target_id: impl Into<String>, props: Props) -> pb::UiPatchOp {
    pb::UiPatchOp {
        op: Some(pb::ui_patch_op::Op::SetProps(pb::SetPropsOp {
            target_id: target_id.into(),
            hidden: props.hidden,
            text: props.text,
            label: props.label,
            value: props.value,
            force_value: props.force_value,
            number_value: props.number_value,
            bool_value: props.bool_value,
            disabled: props.disabled,
            tone: props.tone.map(|t| t as i32),
            importance: props.importance.map(|i| i as i32),
            icon_name: props.icon_name,
            image_url: props.image_url,
            tooltip: props.tooltip,
            selected_tab_id: props.selected_tab_id,
            options: props.options,
            replace_options: props.replace_options,
        })),
    }
}

pub fn set_text(target_id: impl Into<String>, text: impl Into<String>) -> pb::UiPatchOp {
    set_props(target_id, Props::default().text(text))
}

pub fn set_label(target_id: impl Into<String>, label: impl Into<String>) -> pb::UiPatchOp {
    set_props(target_id, Props::default().label(label))
}

pub fn set_value(target_id: impl Into<String>, value: impl Into<String>) -> pb::UiPatchOp {
    set_props(target_id, Props::default().value(value))
}

pub fn set_force_value(target_id: impl Into<String>, value: impl Into<String>) -> pb::UiPatchOp {
    set_props(target_id, Props::default().force_value(value))
}

pub fn set_progress(target_id: impl Into<String>, val: f64) -> pb::UiPatchOp {
    set_props(target_id, Props::default().number(val))
}

pub fn set_slider(target_id: impl Into<String>, val: f64) -> pb::UiPatchOp {
    set_props(target_id, Props::default().number(val))
}

pub fn set_checked(target_id: impl Into<String>, checked: bool) -> pb::UiPatchOp {
    set_props(target_id, Props::default().bool_val(checked))
}

pub fn set_disabled(target_id: impl Into<String>, disabled: bool) -> pb::UiPatchOp {
    set_props(target_id, Props::default().disabled(disabled))
}

pub fn set_hidden(target_id: impl Into<String>, hidden: bool) -> pb::UiPatchOp {
    set_props(target_id, Props::default().hidden(hidden))
}

pub fn set_tone(target_id: impl Into<String>, tone: pb::SemanticTone) -> pb::UiPatchOp {
    set_props(target_id, Props::default().tone(tone))
}

pub fn set_importance(target_id: impl Into<String>, imp: pb::ButtonImportance) -> pb::UiPatchOp {
    set_props(target_id, Props::default().importance(imp))
}

pub fn set_icon(target_id: impl Into<String>, icon_name: impl Into<String>) -> pb::UiPatchOp {
    set_props(target_id, Props::default().icon(icon_name))
}

pub fn set_image_url(target_id: impl Into<String>, raw_url: impl Into<String>) -> pb::UiPatchOp {
    set_props(target_id, Props::default().image_url(raw_url))
}

pub fn set_tooltip(target_id: impl Into<String>, tooltip: impl Into<String>) -> pb::UiPatchOp {
    set_props(target_id, Props::default().tooltip(tooltip))
}

pub fn set_options<I, S>(target_id: impl Into<String>, options: I) -> pb::UiPatchOp
where
    I: IntoIterator<Item = S>,
    S: Into<String>,
{
    set_props(target_id, Props::default().options(options))
}

pub fn select_tab(target_id: impl Into<String>, tab_id: impl Into<String>) -> pb::UiPatchOp {
    set_props(target_id, Props::default().selected_tab(tab_id))
}

pub fn replace_node(target_id: impl Into<String>, node: Option<pb::UiNode>) -> pb::UiPatchOp {
    pb::UiPatchOp {
        op: Some(pb::ui_patch_op::Op::ReplaceSubtree(pb::ReplaceSubtreeOp {
            target_id: target_id.into(),
            node,
        })),
    }
}

pub fn insert_child(
    parent_id: impl Into<String>,
    index: i32,
    node: Option<pb::UiNode>,
) -> pb::UiPatchOp {
    pb::UiPatchOp {
        op: Some(pb::ui_patch_op::Op::InsertChild(pb::InsertChildOp {
            parent_id: parent_id.into(),
            index,
            node,
        })),
    }
}

pub fn remove_child(target_id: impl Into<String>) -> pb::UiPatchOp {
    pb::UiPatchOp {
        op: Some(pb::ui_patch_op::Op::RemoveChild(pb::RemoveChildOp {
            target_id: target_id.into(),
        })),
    }
}

pub fn toast(message: impl Into<String>, tone: pb::SemanticTone) -> pb::UiPatchOp {
    pb::UiPatchOp {
        op: Some(pb::ui_patch_op::Op::ShowToast(pb::ShowToastOp {
            message: message.into(),
            tone: tone as i32,
        })),
    }
}

pub fn confirm(
    dialog_id: impl Into<String>,
    title: impl Into<String>,
    body: impl Into<String>,
    confirm_label: impl Into<String>,
    cancel_label: impl Into<String>,
) -> pb::UiPatchOp {
    pb::UiPatchOp {
        op: Some(pb::ui_patch_op::Op::ShowDialog(pb::ShowDialogOp {
            dialog_id: dialog_id.into(),
            title: title.into(),
            body: body.into(),
            confirm_label: confirm_label.into(),
            cancel_label: cancel_label.into(),
        })),
    }
}

pub fn save_file(
    default_filename: impl Into<String>,
    data: Vec<u8>,
    mime_type: impl Into<String>,
) -> pb::UiPatchOp {
    pb::UiPatchOp {
        op: Some(pb::ui_patch_op::Op::SaveFile(pb::SaveFileOp {
            default_filename: default_filename.into(),
            data,
            mime_type: mime_type.into(),
        })),
    }
}
