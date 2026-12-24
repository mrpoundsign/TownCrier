use crate::irc::{parse_irc_line, ParsedIrcMessage};

#[test]
fn parse_privmsg_tags_badges_emotes_bits_reply_ctcp() {
    let line = "@badge-info=;badges=moderator/1,bot-badge/1,subscriber/12;bits=100;color=#1E90FF;custom-reward-id=rew-1;display-name=AliceBot;emotes=25:8-12,14-18;id=msg-1;reply-parent-msg-id=parent-1;reply-parent-user-id=u0;reply-parent-user-login=bob;reply-parent-display-name=Bob;reply-parent-msg-body=hey\\sthere;room-id=99;tmi-sent-ts=1700000000000;user-id=u1 :alicebot!alicebot@alicebot.tmi.twitch.tv PRIVMSG #MrPoundSign :\x01ACTION Kappa Kappa Cheer100\x01";

    let Some(ParsedIrcMessage::PrivateMessage(pm)) = parse_irc_line(line) else {
        panic!("expected PrivateMessage");
    };
    assert_eq!(pm.id, "msg-1");
    assert_eq!(pm.channel, "mrpoundsign");
    assert_eq!(pm.user.id, "u1");
    assert_eq!(pm.user.name, "alicebot");
    assert_eq!(pm.user.display_name, "AliceBot");
    assert_eq!(pm.user.color, "#1E90FF");
    assert_eq!(pm.user.badges.get("moderator"), Some(&1));
    assert_eq!(pm.user.badges.get("bot-badge"), Some(&1));
    assert_eq!(pm.user.badges.get("subscriber"), Some(&12));
    assert_eq!(pm.bits, 100);
    assert_eq!(pm.custom_reward_id, "rew-1");
    assert!(pm.action);
    assert_eq!(pm.message, "Kappa Kappa Cheer100");
    assert_eq!(pm.emotes.len(), 1);
    assert_eq!(pm.emotes[0].id, "25");
    assert_eq!(pm.emotes[0].positions.len(), 2);
    assert_eq!(pm.emotes[0].positions[0].start, 0);
    assert_eq!(pm.emotes[0].positions[0].end, 4);
    let reply = pm.reply.expect("reply");
    assert_eq!(reply.parent_msg_id, "parent-1");
    assert_eq!(reply.parent_user_login, "bob");
    assert_eq!(reply.parent_msg_body, "hey there");
}

#[test]
fn parse_usernotice_and_moderation_lines() {
    let notice = "@badges=subscriber/6;color=#FF0000;display-name=Carol;id=un-1;login=carol;msg-id=resub;msg-param-cumulative-months=6;msg-param-sub-plan=1000;user-id=u3 :tmi.twitch.tv USERNOTICE #mrpoundsign :6 months hype!";
    let Some(ParsedIrcMessage::UserNotice(un)) = parse_irc_line(notice) else {
        panic!("expected UserNotice");
    };
    assert_eq!(un.id, "un-1");
    assert_eq!(un.msg_id, "resub");
    assert_eq!(un.channel, "mrpoundsign");
    assert_eq!(un.user.name, "carol");
    assert_eq!(un.user.display_name, "Carol");
    assert_eq!(un.message, "6 months hype!");
    assert_eq!(
        un.msg_params
            .get("msg-param-cumulative-months")
            .map(String::as_str),
        Some("6")
    );

    let clear_msg = "@target-msg-id=bad-1 :tmi.twitch.tv CLEARMSG #mrpoundsign :spam";
    let Some(ParsedIrcMessage::ClearMessage(cm)) = parse_irc_line(clear_msg) else {
        panic!("expected ClearMessage");
    };
    assert_eq!(cm.channel, "mrpoundsign");
    assert_eq!(cm.target_msg_id, "bad-1");

    let clear_chat_ban = "@target-user-id=u9 :tmi.twitch.tv CLEARCHAT #mrpoundsign :troll";
    let Some(ParsedIrcMessage::ClearChat(cc)) = parse_irc_line(clear_chat_ban) else {
        panic!("expected ClearChat");
    };
    assert_eq!(cc.target_username, "troll");
    assert_eq!(cc.target_user_id, "u9");

    let clear_chat_all = ":tmi.twitch.tv CLEARCHAT #mrpoundsign";
    let Some(ParsedIrcMessage::ClearChat(cc2)) = parse_irc_line(clear_chat_all) else {
        panic!("expected ClearChat");
    };
    assert!(cc2.target_username.is_empty());

    assert_eq!(
        parse_irc_line("PING :tmi.twitch.tv"),
        Some(ParsedIrcMessage::Ping("tmi.twitch.tv".into()))
    );
}
