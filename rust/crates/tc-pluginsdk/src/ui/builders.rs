//! Declarative `UINode` builder functions mirroring `pkg/pluginsdk/ui/builders.go`.

use tc_proto::plugin::v1 as pb;

fn node(id: impl Into<String>, kind: pb::ui_node::Kind) -> pb::UiNode {
    pb::UiNode {
        id: id.into(),
        hidden: false,
        kind: Some(kind),
    }
}

pub fn mark_hidden(mut n: pb::UiNode, hidden: bool) -> pb::UiNode {
    n.hidden = hidden;
    n
}

pub fn vbox(id: impl Into<String>, children: Vec<pb::UiNode>) -> pb::UiNode {
    node(id, pb::ui_node::Kind::Vbox(pb::VBoxNode { children }))
}

pub fn hbox(id: impl Into<String>, children: Vec<pb::UiNode>) -> pb::UiNode {
    node(id, pb::ui_node::Kind::Hbox(pb::HBoxNode { children }))
}

pub fn border(
    id: impl Into<String>,
    top: Option<pb::UiNode>,
    bottom: Option<pb::UiNode>,
    left: Option<pb::UiNode>,
    right: Option<pb::UiNode>,
    center: Option<pb::UiNode>,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Border(Box::new(pb::BorderNode {
            top: top.map(Box::new),
            bottom: bottom.map(Box::new),
            left: left.map(Box::new),
            right: right.map(Box::new),
            center: center.map(Box::new),
        })),
    )
}

pub fn split(
    id: impl Into<String>,
    orientation: pb::Orientation,
    offset: f64,
    leading: Option<pb::UiNode>,
    trailing: Option<pb::UiNode>,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Split(Box::new(pb::SplitNode {
            orientation: orientation as i32,
            offset,
            leading: leading.map(Box::new),
            trailing: trailing.map(Box::new),
        })),
    )
}

pub fn tab(
    id: impl Into<String>,
    title: impl Into<String>,
    icon: impl Into<String>,
    content: Option<pb::UiNode>,
) -> pb::TabItem {
    pb::TabItem {
        id: id.into(),
        title: title.into(),
        icon: icon.into(),
        content,
    }
}

pub fn tabs(
    id: impl Into<String>,
    selected_id: impl Into<String>,
    tabs: Vec<pb::TabItem>,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Tabs(pb::TabsNode {
            tabs,
            selected_id: selected_id.into(),
        }),
    )
}

#[derive(Debug, Clone, Default)]
pub struct ScrollOptions {
    pub horizontal: bool,
    pub min_width: f32,
    pub min_height: f32,
}

impl ScrollOptions {
    pub fn horizontal(mut self) -> Self {
        self.horizontal = true;
        self
    }
    pub fn min_size(mut self, w: f32, h: f32) -> Self {
        self.min_width = w;
        self.min_height = h;
        self
    }
}

pub fn scroll(id: impl Into<String>, content: Option<pb::UiNode>) -> pb::UiNode {
    scroll_with(id, content, ScrollOptions::default())
}

pub fn scroll_with(
    id: impl Into<String>,
    content: Option<pb::UiNode>,
    opts: ScrollOptions,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Scroll(Box::new(pb::ScrollNode {
            content: content.map(Box::new),
            horizontal: opts.horizontal,
            min_width: opts.min_width,
            min_height: opts.min_height,
        })),
    )
}

pub fn grid(id: impl Into<String>, mut cols: i32, children: Vec<pb::UiNode>) -> pb::UiNode {
    if cols <= 0 {
        cols = 1;
    }
    node(
        id,
        pb::ui_node::Kind::Grid(pb::GridNode {
            columns: cols,
            children,
        }),
    )
}

pub fn card(
    id: impl Into<String>,
    title: impl Into<String>,
    subtitle: impl Into<String>,
    content: Option<pb::UiNode>,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Card(Box::new(pb::CardNode {
            title: title.into(),
            subtitle: subtitle.into(),
            content: content.map(Box::new),
        })),
    )
}

pub fn padded(id: impl Into<String>, content: Option<pb::UiNode>) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Padded(Box::new(pb::PaddedNode {
            content: content.map(Box::new),
        })),
    )
}

pub fn spacer(id: impl Into<String>) -> pb::UiNode {
    node(id, pb::ui_node::Kind::Spacer(pb::SpacerNode {}))
}

pub fn separator(id: impl Into<String>) -> pb::UiNode {
    node(id, pb::ui_node::Kind::Separator(pb::SeparatorNode {}))
}

#[derive(Debug, Clone, Default)]
pub struct TextOptions {
    pub size: f32,
    pub bold: bool,
    pub italic: bool,
    pub monospace: bool,
    pub align: pb::TextAlign,
    pub wrap: bool,
    pub truncate: bool,
    pub tone: pb::SemanticTone,
}

impl TextOptions {
    pub fn size(mut self, size: f32) -> Self {
        self.size = size;
        self
    }
    pub fn bold(mut self) -> Self {
        self.bold = true;
        self
    }
    pub fn italic(mut self) -> Self {
        self.italic = true;
        self
    }
    pub fn monospace(mut self) -> Self {
        self.monospace = true;
        self
    }
    pub fn align(mut self, align: pb::TextAlign) -> Self {
        self.align = align;
        self
    }
    pub fn wrap(mut self) -> Self {
        self.wrap = true;
        self
    }
    pub fn truncate(mut self) -> Self {
        self.truncate = true;
        self
    }
    pub fn tone(mut self, tone: pb::SemanticTone) -> Self {
        self.tone = tone;
        self
    }
}

pub fn text(id: impl Into<String>, value: impl Into<String>) -> pb::UiNode {
    text_with(id, value, TextOptions::default())
}

pub fn text_with(id: impl Into<String>, value: impl Into<String>, opts: TextOptions) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Text(pb::TextNode {
            text: value.into(),
            size: opts.size,
            bold: opts.bold,
            italic: opts.italic,
            monospace: opts.monospace,
            align: opts.align as i32,
            wrap: opts.wrap,
            tone: opts.tone as i32,
            truncate: opts.truncate,
        }),
    )
}

pub fn badge(id: impl Into<String>, text: impl Into<String>, tone: pb::SemanticTone) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Badge(pb::BadgeNode {
            text: text.into(),
            tone: tone as i32,
        }),
    )
}

#[derive(Debug, Clone, Default)]
pub struct ImageOptions {
    pub fill_mode: pb::ImageFillMode,
}

impl ImageOptions {
    pub fn fill_mode(mut self, mode: pb::ImageFillMode) -> Self {
        self.fill_mode = mode;
        self
    }
}

pub fn image_url(id: impl Into<String>, raw_url: impl Into<String>, w: f32, h: f32) -> pb::UiNode {
    image_url_with(id, raw_url, w, h, ImageOptions::default())
}

pub fn image_url_with(
    id: impl Into<String>,
    raw_url: impl Into<String>,
    w: f32,
    h: f32,
    opts: ImageOptions,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Image(pb::ImageNode {
            url: raw_url.into(),
            data: Vec::new(),
            icon_name: String::new(),
            width: w,
            height: h,
            fill_mode: opts.fill_mode as i32,
        }),
    )
}

pub fn image_bytes(id: impl Into<String>, data: Vec<u8>, w: f32, h: f32) -> pb::UiNode {
    image_bytes_with(id, data, w, h, ImageOptions::default())
}

pub fn image_bytes_with(
    id: impl Into<String>,
    data: Vec<u8>,
    w: f32,
    h: f32,
    opts: ImageOptions,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Image(pb::ImageNode {
            url: String::new(),
            data,
            icon_name: String::new(),
            width: w,
            height: h,
            fill_mode: opts.fill_mode as i32,
        }),
    )
}

pub fn image_icon(
    id: impl Into<String>,
    icon_name: impl Into<String>,
    w: f32,
    h: f32,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Image(pb::ImageNode {
            url: String::new(),
            data: Vec::new(),
            icon_name: icon_name.into(),
            width: w,
            height: h,
            fill_mode: pb::ImageFillMode::ImageFillContain as i32,
        }),
    )
}

#[derive(Debug, Clone, Default)]
pub struct ProgressOptions {
    pub indeterminate: bool,
}

impl ProgressOptions {
    pub fn indeterminate(mut self) -> Self {
        self.indeterminate = true;
        self
    }
}

pub fn progress(id: impl Into<String>, val: f64) -> pb::UiNode {
    progress_with(id, val, ProgressOptions::default())
}

pub fn progress_with(id: impl Into<String>, val: f64, opts: ProgressOptions) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Progress(pb::ProgressNode {
            value: val,
            indeterminate: opts.indeterminate,
        }),
    )
}

#[derive(Debug, Clone, Default)]
pub struct MeterOptions {
    pub peak: f64,
    pub label: String,
    pub tone: pb::SemanticTone,
}

impl MeterOptions {
    pub fn peak(mut self, peak: f64) -> Self {
        self.peak = peak;
        self
    }
    pub fn label(mut self, label: impl Into<String>) -> Self {
        self.label = label.into();
        self
    }
    pub fn tone(mut self, tone: pb::SemanticTone) -> Self {
        self.tone = tone;
        self
    }
}

pub fn meter(id: impl Into<String>, val: f64) -> pb::UiNode {
    meter_with(id, val, MeterOptions::default())
}

pub fn meter_with(id: impl Into<String>, val: f64, opts: MeterOptions) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Meter(pb::MeterNode {
            value: val,
            peak: opts.peak,
            label: opts.label,
            tone: opts.tone as i32,
        }),
    )
}

pub fn markdown(id: impl Into<String>, md: impl Into<String>) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Markdown(pb::MarkdownNode {
            markdown: md.into(),
        }),
    )
}

pub fn empty_state(
    id: impl Into<String>,
    title: impl Into<String>,
    subtitle: impl Into<String>,
    icon_name: impl Into<String>,
    action_id: impl Into<String>,
    action_label: impl Into<String>,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::EmptyState(pb::EmptyStateNode {
            title: title.into(),
            subtitle: subtitle.into(),
            icon_name: icon_name.into(),
            action_id: action_id.into(),
            action_label: action_label.into(),
        }),
    )
}

#[derive(Debug, Clone, Default)]
pub struct ButtonOptions {
    pub icon_name: String,
    pub importance: pb::ButtonImportance,
    pub tooltip: String,
    pub disabled: bool,
}

impl ButtonOptions {
    pub fn icon(mut self, icon_name: impl Into<String>) -> Self {
        self.icon_name = icon_name.into();
        self
    }
    pub fn importance(mut self, importance: pb::ButtonImportance) -> Self {
        self.importance = importance;
        self
    }
    pub fn tooltip(mut self, tooltip: impl Into<String>) -> Self {
        self.tooltip = tooltip.into();
        self
    }
    pub fn disabled(mut self, disabled: bool) -> Self {
        self.disabled = disabled;
        self
    }
}

pub fn button(id: impl Into<String>, label: impl Into<String>) -> pb::UiNode {
    button_with(id, label, ButtonOptions::default())
}

pub fn button_with(
    id: impl Into<String>,
    label: impl Into<String>,
    opts: ButtonOptions,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Button(pb::ButtonNode {
            label: label.into(),
            icon_name: opts.icon_name,
            importance: opts.importance as i32,
            tooltip: opts.tooltip,
            disabled: opts.disabled,
        }),
    )
}

#[derive(Debug, Clone, Default)]
pub struct TextInputOptions {
    pub placeholder: String,
    pub value: String,
    pub force_value: bool,
    pub multiline: bool,
    pub password: bool,
    pub debounce_ms: u32,
    pub disabled: bool,
}

impl TextInputOptions {
    pub fn placeholder(mut self, placeholder: impl Into<String>) -> Self {
        self.placeholder = placeholder.into();
        self
    }
    pub fn value(mut self, value: impl Into<String>) -> Self {
        self.value = value.into();
        self
    }
    pub fn force_value(mut self, force: bool) -> Self {
        self.force_value = force;
        self
    }
    pub fn multiline(mut self) -> Self {
        self.multiline = true;
        self
    }
    pub fn password(mut self) -> Self {
        self.password = true;
        self
    }
    pub fn debounce_ms(mut self, ms: u32) -> Self {
        self.debounce_ms = ms;
        self
    }
    pub fn disabled(mut self, disabled: bool) -> Self {
        self.disabled = disabled;
        self
    }
}

pub fn text_input(id: impl Into<String>) -> pb::UiNode {
    text_input_with(id, TextInputOptions::default())
}

pub fn text_input_with(id: impl Into<String>, opts: TextInputOptions) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::TextInput(pb::TextInputNode {
            placeholder: opts.placeholder,
            value: opts.value,
            multiline: opts.multiline,
            password: opts.password,
            debounce_ms: opts.debounce_ms,
            disabled: opts.disabled,
            force_value: opts.force_value,
        }),
    )
}

#[derive(Debug, Clone, Default)]
pub struct CheckboxOptions {
    pub disabled: bool,
}

impl CheckboxOptions {
    pub fn disabled(mut self, disabled: bool) -> Self {
        self.disabled = disabled;
        self
    }
}

pub fn checkbox(id: impl Into<String>, label: impl Into<String>, checked: bool) -> pb::UiNode {
    checkbox_with(id, label, checked, CheckboxOptions::default())
}

pub fn checkbox_with(
    id: impl Into<String>,
    label: impl Into<String>,
    checked: bool,
    opts: CheckboxOptions,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Checkbox(pb::CheckboxNode {
            label: label.into(),
            checked,
            disabled: opts.disabled,
        }),
    )
}

#[derive(Debug, Clone, Default)]
pub struct SelectOptions {
    pub placeholder: String,
    pub disabled: bool,
}

impl SelectOptions {
    pub fn placeholder(mut self, placeholder: impl Into<String>) -> Self {
        self.placeholder = placeholder.into();
        self
    }
    pub fn disabled(mut self, disabled: bool) -> Self {
        self.disabled = disabled;
        self
    }
}

pub fn select<I, S>(id: impl Into<String>, options: I, selected: impl Into<String>) -> pb::UiNode
where
    I: IntoIterator<Item = S>,
    S: Into<String>,
{
    select_with(id, options, selected, SelectOptions::default())
}

pub fn select_with<I, S>(
    id: impl Into<String>,
    options: I,
    selected: impl Into<String>,
    opts: SelectOptions,
) -> pb::UiNode
where
    I: IntoIterator<Item = S>,
    S: Into<String>,
{
    node(
        id,
        pb::ui_node::Kind::Select(pb::SelectNode {
            options: options.into_iter().map(Into::into).collect(),
            selected: selected.into(),
            placeholder: opts.placeholder,
            disabled: opts.disabled,
        }),
    )
}

#[derive(Debug, Clone, Default)]
pub struct SliderOptions {
    pub disabled: bool,
}

impl SliderOptions {
    pub fn disabled(mut self, disabled: bool) -> Self {
        self.disabled = disabled;
        self
    }
}

pub fn slider(id: impl Into<String>, min: f64, max: f64, step: f64, value: f64) -> pb::UiNode {
    slider_with(id, min, max, step, value, SliderOptions::default())
}

pub fn slider_with(
    id: impl Into<String>,
    min: f64,
    max: f64,
    step: f64,
    value: f64,
    opts: SliderOptions,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::Slider(pb::SliderNode {
            min,
            max,
            step,
            value,
            disabled: opts.disabled,
        }),
    )
}

pub fn list_row(key: impl Into<String>, content: Option<pb::UiNode>) -> pb::VirtualListRow {
    pb::VirtualListRow {
        key: key.into(),
        content,
    }
}

#[derive(Debug, Clone, Default)]
pub struct VirtualListOptions {
    pub min_height: f32,
}

impl VirtualListOptions {
    pub fn min_height(mut self, h: f32) -> Self {
        self.min_height = h;
        self
    }
}

pub fn virtual_list(id: impl Into<String>, rows: Vec<pb::VirtualListRow>) -> pb::UiNode {
    virtual_list_with(id, rows, VirtualListOptions::default())
}

pub fn virtual_list_with(
    id: impl Into<String>,
    rows: Vec<pb::VirtualListRow>,
    opts: VirtualListOptions,
) -> pb::UiNode {
    node(
        id,
        pb::ui_node::Kind::VirtualList(pb::VirtualListNode {
            rows,
            min_height: opts.min_height,
        }),
    )
}
